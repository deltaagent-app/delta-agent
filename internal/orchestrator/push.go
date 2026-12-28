package orchestrator

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Web Push (RFC 8030) to browsers: a phone's home-screen app or a desktop
// browser. The server signs each push with its VAPID key (RFC 8292) and
// encrypts the payload to the subscription's keys (RFC 8291, aes128gcm), so
// the push service relays it without reading it. A device is a notification
// channel like a webhook destination: its deliveries go through the delivery
// log, retries, quiet hours and digests (notify_channels.go).

const (
	// pushDevicePrefix starts a device id, which is also its destination
	// name in the delivery log.
	pushDevicePrefix = "psh_"
	// pushTimeout bounds one request to a push service.
	pushTimeout = 10 * time.Second
	// pushTTL is how long a push service keeps a message for a device that
	// is offline. A needs_input older than this is stale.
	pushTTL = 12 * time.Hour
	// pushRecordSize is the aes128gcm record size; the payload is one
	// record.
	pushRecordSize = 4096
	// pushLabelMax bounds a device label, in runes.
	pushLabelMax = 80
	// pushDeviceMax bounds how many devices may subscribe.
	pushDeviceMax = 50
	// pushVAPIDTTL is how long one VAPID token is valid (at most 24 h).
	pushVAPIDTTL = 12 * time.Hour
	// pushFallbackSubject is the VAPID contact when no https origin is
	// known. Push services use it only to reach the operator.
	pushFallbackSubject = "mailto:noreply@platform.invalid"
)

// pushTransport carries requests to push services; nil is Go's default.
// Tests point it at their own TLS server.
var pushTransport http.RoundTripper

// defaultPushEvents are what a new device receives: the moments a human is
// needed.
func defaultPushEvents() []string {
	return []string{
		config.WebhookEventNeedsInput, config.WebhookEventReview, config.WebhookEventFailed,
		config.WebhookEventBakeOffReady, config.WebhookEventAgentSchedule, config.WebhookEventAgentWaiting,
	}
}

// pushState caches the devices (the channel list is read on every
// transition), the accounts as notification routing sees them
// (notify_people.go) and the parsed VAPID key. mu is a leaf lock.
type pushState struct {
	mu      sync.Mutex
	devices []model.PushDevice
	people  map[string]personNotify
	// peopleAt is when the read that filled people began.
	peopleAt time.Time
	key      *vapidKey
}

type vapidKey struct {
	priv *ecdsa.PrivateKey
	// public is the uncompressed P-256 point, base64url without padding:
	// the applicationServerKey a browser subscribes with.
	public string
}

// pushDevices returns a copy of the cached devices.
func (o *Orchestrator) pushDevices() []model.PushDevice {
	o.push.mu.Lock()
	defer o.push.mu.Unlock()
	out := make([]model.PushDevice, len(o.push.devices))
	copy(out, o.push.devices)
	return out
}

// loadPushDevices fills the cache at boot: the devices and the accounts
// they belong to. A read failure leaves it empty: push is off until the next
// change reloads it (a personal device is skipped while its owner is
// unknown).
func (o *Orchestrator) loadPushDevices() {
	if o.st == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), webhookStoreTimeout)
	defer cancel()
	if err := o.refreshNotifyPeople(ctx); err != nil {
		o.log.Warn("notify: people not loaded", "err", err)
	}
	if err := o.refreshPushDevices(ctx); err != nil {
		o.log.Warn("push: devices not loaded", "err", err)
	}
}

func (o *Orchestrator) refreshPushDevices(ctx context.Context) error {
	devices, err := o.st.ListPushDevices(ctx)
	if err != nil {
		return err
	}
	o.push.mu.Lock()
	o.push.devices = devices
	o.push.mu.Unlock()
	return nil
}

// pushKey returns the VAPID key, creating and storing one on first use. The
// store keeps the first key written, so concurrent first uses agree.
func (o *Orchestrator) pushKey(ctx context.Context) (*vapidKey, error) {
	o.push.mu.Lock()
	cached := o.push.key
	o.push.mu.Unlock()
	if cached != nil {
		return cached, nil
	}
	stored, err := o.st.GetPushKey(ctx)
	if errors.Is(err, store.ErrNotFound) {
		priv, genErr := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if genErr != nil {
			return nil, fmt.Errorf("push: generate VAPID key: %w", genErr)
		}
		raw, genErr := priv.Bytes()
		if genErr != nil {
			return nil, fmt.Errorf("push: encode VAPID key: %w", genErr)
		}
		pub, genErr := priv.PublicKey.Bytes()
		if genErr != nil {
			return nil, fmt.Errorf("push: encode VAPID key: %w", genErr)
		}
		stored, err = o.st.EnsurePushKey(ctx, model.PushKey{PrivateKey: b64url(raw), PublicKey: b64url(pub)})
		if err == nil {
			o.log.Info("push: VAPID key created")
		}
	}
	if err != nil {
		return nil, err
	}
	key, err := parseVAPIDKey(stored.PrivateKey)
	if err != nil {
		return nil, err
	}
	o.push.mu.Lock()
	if o.push.key == nil {
		o.push.key = key
	}
	key = o.push.key
	o.push.mu.Unlock()
	return key, nil
}

func parseVAPIDKey(private string) (*vapidKey, error) {
	raw, err := decodeB64(private)
	if err != nil {
		return nil, fmt.Errorf("push: stored VAPID key is not base64url: %w", err)
	}
	priv, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), raw)
	if err != nil {
		return nil, fmt.Errorf("push: stored VAPID key: %w", err)
	}
	pub, err := priv.PublicKey.Bytes()
	if err != nil {
		return nil, fmt.Errorf("push: stored VAPID key: %w", err)
	}
	return &vapidKey{priv: priv, public: b64url(pub)}, nil
}

func b64url(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// decodeB64 reads base64url or standard base64, padded or not: browsers
// hand out base64url, some clients re-encode it.
func decodeB64(s string) ([]byte, error) {
	s = strings.TrimRight(strings.TrimSpace(s), "=")
	s = strings.NewReplacer("+", "-", "/", "_").Replace(s)
	return base64.RawURLEncoding.DecodeString(s)
}

// PushDeviceView is a device as the API returns it: no keys, and the
// endpoint reduced to the push service's scheme and host.
type PushDeviceView struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	// Owner names the account the device belongs to; null for a shared
	// device. Mine marks the asking person's own.
	Owner            *model.PersonRef `json:"owner"`
	Mine             bool             `json:"mine,omitempty"`
	Endpoint         string           `json:"endpoint"`
	Origin           string           `json:"origin,omitempty"`
	Events           []string         `json:"events"`
	Projects         []string         `json:"projects"`
	Digest           string           `json:"digest"`
	IgnoreQuietHours bool             `json:"ignore_quiet_hours"`
	CreatedAt        time.Time        `json:"created_at"`
	UpdatedAt        time.Time        `json:"updated_at"`
	LastSuccessAt    *time.Time       `json:"last_success_at,omitempty"`
	LastError        string           `json:"last_error,omitempty"`
	LastErrorAt      *time.Time       `json:"last_error_at,omitempty"`
}

// pushDeviceView is d as p sees it.
func (o *Orchestrator) pushDeviceView(p Person, d model.PushDevice) PushDeviceView {
	v := pushDeviceView(d)
	v.Owner = o.personRef(d.UserID)
	v.Mine = d.UserID != "" && d.UserID == p.UserID
	return v
}

func pushDeviceView(d model.PushDevice) PushDeviceView {
	endpoint := "…"
	if u, err := url.Parse(d.Endpoint); err == nil && u.Host != "" {
		endpoint = u.Scheme + "://" + u.Host
	}
	return PushDeviceView{
		ID: d.ID, Label: d.Label, Endpoint: endpoint, Origin: d.Origin,
		Events: append([]string{}, d.Events...), Projects: append([]string{}, d.Projects...),
		Digest: d.Digest, IgnoreQuietHours: d.IgnoreQuietHours,
		CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt,
		LastSuccessAt: d.LastSuccessAt, LastError: d.LastError, LastErrorAt: d.LastErrorAt,
	}
}

// PushInfo is GET /api/push.
type PushInfo struct {
	Offline   bool             `json:"offline,omitempty"`
	PublicKey string           `json:"public_key"`
	Devices   []PushDeviceView `json:"devices"`
}

// PushInfo returns the VAPID public key (created on first use) and the
// devices p may see: a person's own and the shared ones, or every device
// for an admin and the operator.
func (o *Orchestrator) PushInfo(ctx context.Context, p Person) (*PushInfo, error) {
	key, err := o.pushKey(ctx)
	if err != nil {
		return nil, err
	}
	devices := o.pushDevices()
	out := &PushInfo{Offline: o.Offline(), PublicKey: key.public, Devices: make([]PushDeviceView, 0, len(devices))}
	for _, d := range devices {
		if p.sees(d.UserID) {
			out.Devices = append(out.Devices, o.pushDeviceView(p, d))
		}
	}
	return out, nil
}

// visibleDevice finds a device p may change: their own, or any for an admin
// and the operator. Anyone else's, and a shared one for a person who is no
// admin, is not found, so its existence stays private.
func (o *Orchestrator) visibleDevice(p Person, id string) (*model.PushDevice, error) {
	id = strings.TrimSpace(id)
	for _, d := range o.pushDevices() {
		if d.ID == id && p.manages(d.UserID) {
			d := d
			return &d, nil
		}
	}
	return nil, fmt.Errorf("%w: push device %s", ErrNotFound, id)
}

// PushKeys are a subscription's keys, as PushSubscription.toJSON() names
// them.
type PushKeys struct {
	P256DH string `json:"p256dh"`
	Auth   string `json:"auth"`
}

// PushSubscribeInput is POST /api/push/devices: the browser's subscription
// plus optional routing. Origin is the page origin the request came from,
// set by the API from its Origin header.
type PushSubscribeInput struct {
	Endpoint         string    `json:"endpoint"`
	Keys             PushKeys  `json:"keys"`
	Label            *string   `json:"label,omitempty"`
	Events           *[]string `json:"events,omitempty"`
	Projects         *[]string `json:"projects,omitempty"`
	Digest           *string   `json:"digest,omitempty"`
	IgnoreQuietHours *bool     `json:"ignore_quiet_hours,omitempty"`
	// Replaces names the device this subscription renews, by id or by its
	// old endpoint: the push service gave the browser a new endpoint. The
	// new device takes its label and routing, and the old one is removed.
	Replaces string `json:"replaces,omitempty"`
	Origin   string `json:"-"`
}

// PushDevicePatch is PATCH /api/push/devices/{id}; omitted fields stay.
type PushDevicePatch struct {
	Label            *string   `json:"label,omitempty"`
	Events           *[]string `json:"events,omitempty"`
	Projects         *[]string `json:"projects,omitempty"`
	Digest           *string   `json:"digest,omitempty"`
	IgnoreQuietHours *bool     `json:"ignore_quiet_hours,omitempty"`
}

// SubscribePush registers a browser's subscription for p: a signed-in
// person owns the device, the operator registers a shared one. The same
// endpoint again (a reload) keeps the device and its routing unless routing
// is given, and moves it to p when someone else held it (one browser, a new
// person signed in on it); a new endpoint that replaces a known device takes
// over its label and routing and removes it. created reports a new device.
func (o *Orchestrator) SubscribePush(ctx context.Context, p Person, in PushSubscribeInput) (*PushDeviceView, bool, error) {
	if o.Offline() {
		return nil, false, ErrOffline
	}
	endpoint := strings.TrimSpace(in.Endpoint)
	if err := validatePushEndpoint(endpoint); err != nil {
		return nil, false, err
	}
	p256dh, auth, err := validatePushKeys(in.Keys)
	if err != nil {
		return nil, false, err
	}
	// A known endpoint starts from its stored routing; a renewal from the
	// routing of the device it replaces.
	replaces := strings.TrimSpace(in.Replaces)
	var current, replaced *model.PushDevice
	for _, d := range o.pushDevices() {
		if d.Endpoint == endpoint {
			d := d
			current = &d
		} else if replaces != "" && (d.ID == replaces || d.Endpoint == replaces) && p.manages(d.UserID) {
			// Only a device the subscriber may change is renewed: a stale
			// id from another person's browser starts a new device.
			d := d
			replaced = &d
		}
	}
	if current == nil && replaced != nil {
		current = replaced
	} else {
		replaced = nil
	}
	dev := model.PushDevice{
		ID: newID(pushDevicePrefix), UserID: p.UserID, Endpoint: endpoint, P256DH: b64url(p256dh), Auth: b64url(auth),
		Label: "Browser", Events: defaultPushEvents(), Projects: []string{},
		Origin: pushOrigin(in.Origin),
	}
	if current != nil && current.UserID != p.UserID && current.Endpoint == endpoint {
		// The browser changed hands: it keeps nothing of its last owner's
		// routing, and what was held for them is theirs, not the new
		// owner's.
		o.log.Info("push: device moves to another account", "device", current.ID, "from", current.UserID, "to", p.UserID)
		if _, err := o.st.DeletePushDevice(ctx, current.ID); err != nil {
			return nil, false, err
		}
		o.pushDevicesChanged(ctx)
		current = nil
	}
	if current != nil {
		dev.Label, dev.Events, dev.Projects = current.Label, current.Events, current.Projects
		dev.Digest, dev.IgnoreQuietHours = current.Digest, current.IgnoreQuietHours
		if dev.Origin == "" {
			dev.Origin = current.Origin
		}
	}
	if current == nil && len(o.pushDevices()) >= pushDeviceMax {
		return nil, false, conflict("%d push devices are subscribed; remove one first", pushDeviceMax)
	}
	if err := o.applyPushRouting(ctx, &dev, PushDevicePatch{
		Label: in.Label, Events: in.Events, Projects: in.Projects, Digest: in.Digest, IgnoreQuietHours: in.IgnoreQuietHours,
	}); err != nil {
		return nil, false, err
	}
	stored, created, err := o.st.UpsertPushDevice(ctx, dev)
	if err != nil {
		return nil, false, err
	}
	if replaced != nil && replaced.ID != stored.ID {
		// What was held for the old endpoint is dropped with it: the new
		// device starts clean.
		if _, err := o.st.DeletePushDevice(ctx, replaced.ID); err != nil {
			o.log.Warn("push: remove replaced device", "device", replaced.ID, "err", err)
		} else {
			o.log.Info("push: device renewed", "device", stored.ID, "replaces", replaced.ID)
		}
	}
	o.pushDevicesChanged(ctx)
	if created {
		o.log.Info("push: device subscribed", "device", stored.ID, "label", stored.Label,
			"service", pushDeviceView(*stored).Endpoint, "user", stored.UserID)
	}
	view := o.pushDeviceView(p, *stored)
	return &view, created, nil
}

// UpdatePushDevice changes the label or routing of a device p may change.
func (o *Orchestrator) UpdatePushDevice(ctx context.Context, p Person, id string, patch PushDevicePatch) (*PushDeviceView, error) {
	if _, err := o.visibleDevice(p, id); err != nil {
		return nil, err
	}
	dev, err := o.st.GetPushDevice(ctx, strings.TrimSpace(id))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: push device %s", ErrNotFound, id)
		}
		return nil, err
	}
	if err := o.applyPushRouting(ctx, dev, patch); err != nil {
		return nil, err
	}
	stored, err := o.st.UpdatePushDevice(ctx, *dev)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: push device %s", ErrNotFound, id)
		}
		return nil, err
	}
	o.pushDevicesChanged(ctx)
	view := o.pushDeviceView(p, *stored)
	return &view, nil
}

// DeletePushDevice forgets a device p may change and what was held for it.
// Its pending deliveries fail on their next attempt.
func (o *Orchestrator) DeletePushDevice(ctx context.Context, p Person, id string) error {
	if _, err := o.visibleDevice(p, id); err != nil {
		return err
	}
	ok, err := o.st.DeletePushDevice(ctx, strings.TrimSpace(id))
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: push device %s", ErrNotFound, id)
	}
	o.pushDevicesChanged(ctx)
	o.log.Info("push: device removed", "device", id)
	return nil
}

// TestPushDevice sends one test push at once to a device p may change. It
// is not logged or retried, but it updates the device's last success or
// error.
func (o *Orchestrator) TestPushDevice(ctx context.Context, p Person, id string) (*WebhookTestResult, error) {
	if o.Offline() {
		return nil, ErrOffline
	}
	id = strings.TrimSpace(id)
	dev, err := o.visibleDevice(p, id)
	if err != nil {
		return nil, err
	}
	msg := outbound{notice: notice{
		Event: eventTest, Title: "Push works",
		Summary: "Notifications from Delta Agent reach " + dev.Label + ".",
		Path:    "/settings#notifications",
	}}
	raw, err := json.Marshal(msg.payload(formatWebPush))
	if err != nil {
		return nil, fmt.Errorf("encode push: %w", err)
	}
	res := o.sendPush(ctx, *dev, raw)
	o.notePushResult(*dev, res, time.Now().UTC())
	result := &WebhookTestResult{OK: res.err == nil, Status: res.status, Destination: id}
	if res.err != nil {
		result.Error = truncate(res.err.Error(), webhookErrorMaxText)
	}
	return result, nil
}

// applyPushRouting validates a patch onto dev.
func (o *Orchestrator) applyPushRouting(ctx context.Context, dev *model.PushDevice, p PushDevicePatch) error {
	if p.Label != nil {
		label := strings.Join(strings.Fields(*p.Label), " ")
		if label == "" {
			return fmt.Errorf("%w: label cannot be empty", ErrInvalid)
		}
		if utf8.RuneCountInString(label) > pushLabelMax {
			return fmt.Errorf("%w: label is longer than %d characters", ErrInvalid, pushLabelMax)
		}
		dev.Label = label
	}
	if p.Events != nil {
		if len(*p.Events) == 0 {
			return fmt.Errorf("%w: events: pick at least one event, or remove the device", ErrInvalid)
		}
		events, err := config.NormalizeWebhookEvents(*p.Events)
		if err != nil {
			return fmt.Errorf("%w: events: %v", ErrInvalid, err)
		}
		dev.Events = events
	}
	if p.Projects != nil {
		projects, err := o.validRoutingProjects(ctx, *p.Projects)
		if err != nil {
			return err
		}
		dev.Projects = projects
	}
	if p.Digest != nil {
		digest, err := config.NormalizeDigest(*p.Digest)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		dev.Digest = digest
	}
	if p.IgnoreQuietHours != nil {
		dev.IgnoreQuietHours = *p.IgnoreQuietHours
	}
	return nil
}

// validRoutingProjects normalizes a project filter and checks every id names
// a project, as a connection's sharing list does.
func (o *Orchestrator) validRoutingProjects(ctx context.Context, raw []string) ([]string, error) {
	projects, err := config.NormalizeProjects(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	for _, id := range projects {
		if _, err := o.st.GetProject(ctx, id); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, fmt.Errorf("%w: projects: no project %s", ErrInvalid, id)
			}
			return nil, err
		}
	}
	return projects, nil
}

// pushDevicesChanged reloads the cache and tells the settings page.
func (o *Orchestrator) pushDevicesChanged(ctx context.Context) {
	if err := o.refreshPushDevices(ctx); err != nil {
		o.log.Warn("push: reload devices", "err", err)
	}
	o.bus.Publish(events.Event{Type: events.SettingsUpdated})
	o.hooks.wake()
}

// notePushResult records a device's last push, and forgets a device whose
// subscription the push service no longer knows.
func (o *Orchestrator) notePushResult(dev model.PushDevice, res webhookResult, at time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), webhookStoreTimeout)
	defer cancel()
	if res.gone {
		if _, err := o.st.DeletePushDevice(ctx, dev.ID); err != nil {
			o.log.Warn("push: remove expired device", "device", dev.ID, "err", err)
			return
		}
		o.log.Info("push: device removed; its subscription expired", "device", dev.ID, "label", dev.Label)
		o.pushDevicesChanged(ctx)
		return
	}
	errText := ""
	if res.err != nil {
		errText = truncate(res.err.Error(), webhookErrorMaxText)
	}
	if err := o.st.RecordPushResult(ctx, dev.ID, at, errText); err != nil {
		o.log.Debug("push: record result", "device", dev.ID, "err", err)
		return
	}
	if err := o.refreshPushDevices(ctx); err != nil {
		o.log.Debug("push: reload devices", "err", err)
	}
}

func validatePushEndpoint(endpoint string) error {
	if endpoint == "" {
		return fmt.Errorf("%w: endpoint is required", ErrInvalid)
	}
	if len(endpoint) > 2048 {
		return fmt.Errorf("%w: endpoint is too long", ErrInvalid)
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || u.Scheme != "https" {
		return fmt.Errorf("%w: endpoint must be the https URL of a push service", ErrInvalid)
	}
	return nil
}

// validatePushKeys decodes and checks a subscription's keys: a P-256 point
// and a 16-byte auth secret.
func validatePushKeys(k PushKeys) ([]byte, []byte, error) {
	p256dh, err := decodeB64(k.P256DH)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: keys.p256dh is not base64url", ErrInvalid)
	}
	if _, err := ecdh.P256().NewPublicKey(p256dh); err != nil {
		return nil, nil, fmt.Errorf("%w: keys.p256dh is not a P-256 public key", ErrInvalid)
	}
	auth, err := decodeB64(k.Auth)
	if err != nil || len(auth) != 16 {
		return nil, nil, fmt.Errorf("%w: keys.auth must be 16 bytes, base64url", ErrInvalid)
	}
	return p256dh, auth, nil
}

// pushOrigin keeps a page origin that is a plain http(s) origin.
func pushOrigin(raw string) string {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || len(raw) > 200 {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// pushSubject is the VAPID contact: an https origin Delta Agent is reached
// under, the device's own or the configured public URL.
func (o *Orchestrator) pushSubject(dev model.PushDevice) string {
	for _, candidate := range []string{dev.Origin, o.conf().Notifications.PublicURL, o.conf().Server.PublicURL} {
		u, err := url.Parse(candidate)
		if err == nil && u.Scheme == "https" && u.Host != "" && !isLoopbackHost(u.Hostname()) {
			return u.Scheme + "://" + u.Host
		}
	}
	return pushFallbackSubject
}

// sendPush encrypts body to the device and posts it to its push service.
func (o *Orchestrator) sendPush(ctx context.Context, dev model.PushDevice, body []byte) webhookResult {
	if o.Offline() {
		return webhookResult{err: ErrOffline}
	}
	key, err := o.pushKey(ctx)
	if err != nil {
		return webhookResult{retryable: true, err: err}
	}
	p256dh, err := decodeB64(dev.P256DH)
	if err != nil {
		return webhookResult{err: errors.New("push device has no valid key; turn push on again on it")}
	}
	auth, err := decodeB64(dev.Auth)
	if err != nil {
		return webhookResult{err: errors.New("push device has no valid key; turn push on again on it")}
	}
	payload, err := encryptPush(body, p256dh, auth)
	if err != nil {
		return webhookResult{err: fmt.Errorf("encrypt push: %w", err)}
	}
	authz, err := vapidAuthorization(key, dev.Endpoint, o.pushSubject(dev), time.Now())
	if err != nil {
		return webhookResult{err: err}
	}
	var meta struct {
		Urgent bool `json:"urgent"`
	}
	_ = json.Unmarshal(body, &meta)

	ctx, cancel := context.WithTimeout(ctx, pushTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, dev.Endpoint, bytes.NewReader(payload))
	if err != nil {
		return webhookResult{err: errors.New("push device has an invalid endpoint")}
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("TTL", strconv.Itoa(int(pushTTL/time.Second)))
	req.Header.Set("Urgency", "normal")
	if meta.Urgent {
		req.Header.Set("Urgency", "high")
	}
	req.Header.Set("Authorization", authz)
	req.Header.Set("User-Agent", "platform-webpush/1")
	resp, err := (&http.Client{Timeout: pushTimeout, Transport: OutboundTransport{Offline: o.Offline, Base: pushTransport}}).Do(req)
	if err != nil {
		// The endpoint path identifies the subscription: keep it out of
		// errors like a webhook URL.
		return webhookResult{retryable: true, err: sanitizeWebhookError(err, dev.Endpoint)}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return webhookResult{status: resp.StatusCode}
	}
	detail := strings.TrimSpace(string(raw))
	if detail != "" {
		detail = ": " + truncate(detail, 160)
	}
	res := webhookResult{status: resp.StatusCode}
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		res.gone = true
		res.err = fmt.Errorf("the subscription expired (%s); the device was removed", resp.Status)
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		res.retryable = true
		res.retryAfter = parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
		res.err = fmt.Errorf("push service returned %s%s", resp.Status, detail)
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		res.err = fmt.Errorf("push service refused the key (%s%s); turn push off and on again on the device", resp.Status, detail)
	default:
		res.err = fmt.Errorf("push service returned %s%s", resp.Status, detail)
	}
	return res
}

// vapidAuthorization is the Authorization header of RFC 8292: an ES256 JWT
// for the push service's origin, and the public key.
func vapidAuthorization(key *vapidKey, endpoint, subject string, now time.Time) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return "", errors.New("push device has an invalid endpoint")
	}
	header := b64url([]byte(`{"typ":"JWT","alg":"ES256"}`))
	claims, err := json.Marshal(map[string]any{
		"aud": u.Scheme + "://" + u.Host,
		"exp": now.Add(pushVAPIDTTL).Unix(),
		"sub": subject,
	})
	if err != nil {
		return "", err
	}
	signing := header + "." + b64url(claims)
	digest := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, key.priv, digest[:])
	if err != nil {
		return "", fmt.Errorf("sign VAPID token: %w", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return "vapid t=" + signing + "." + b64url(sig) + ", k=" + key.public, nil
}

// encryptPush encrypts plaintext for a subscription with a fresh key pair
// and salt.
func encryptPush(plaintext, uaPublic, authSecret []byte) ([]byte, error) {
	asPriv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	return encryptPushWith(plaintext, uaPublic, authSecret, asPriv, salt)
}

// encryptPushWith is RFC 8291 section 3.4 with RFC 8188 aes128gcm framing:
// one record, padding delimiter 0x02, the sender's public key as key id.
func encryptPushWith(plaintext, uaPublic, authSecret []byte, asPriv *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	if len(plaintext) > pushRecordSize-16-1-86 {
		return nil, fmt.Errorf("payload of %d bytes is too large", len(plaintext))
	}
	ua, err := ecdh.P256().NewPublicKey(uaPublic)
	if err != nil {
		return nil, fmt.Errorf("subscription key: %w", err)
	}
	shared, err := asPriv.ECDH(ua)
	if err != nil {
		return nil, err
	}
	asPublic := asPriv.PublicKey().Bytes()
	keyInfo := append(append([]byte("WebPush: info\x00"), uaPublic...), asPublic...)
	ikm, err := hkdf.Key(sha256.New, shared, authSecret, string(keyInfo), 32)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	record := append(append([]byte(nil), plaintext...), 0x02)
	out := make([]byte, 0, 16+4+1+len(asPublic)+len(record)+gcm.Overhead())
	out = append(out, salt...)
	out = binary.BigEndian.AppendUint32(out, pushRecordSize)
	out = append(out, byte(len(asPublic)))
	out = append(out, asPublic...)
	return gcm.Seal(out, nonce, record, nil), nil
}
