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
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

func mustB64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("decode %q: %v", s, err)
	}
	return b
}

// decryptPush is the user agent's side of RFC 8291: what a browser does with
// a push it receives.
func decryptPush(t *testing.T, body []byte, uaPriv *ecdh.PrivateKey, authSecret []byte) []byte {
	t.Helper()
	if len(body) < 21 {
		t.Fatalf("push body of %d bytes has no header", len(body))
	}
	salt := body[:16]
	rs := binary.BigEndian.Uint32(body[16:20])
	idlen := int(body[20])
	if rs != pushRecordSize || idlen != 65 {
		t.Fatalf("header rs=%d idlen=%d", rs, idlen)
	}
	asPublicRaw := body[21 : 21+idlen]
	ciphertext := body[21+idlen:]
	asPublic, err := ecdh.P256().NewPublicKey(asPublicRaw)
	if err != nil {
		t.Fatalf("sender key: %v", err)
	}
	shared, err := uaPriv.ECDH(asPublic)
	if err != nil {
		t.Fatalf("ECDH: %v", err)
	}
	info := append(append([]byte("WebPush: info\x00"), uaPriv.PublicKey().Bytes()...), asPublicRaw...)
	ikm, _ := hkdf.Key(sha256.New, shared, authSecret, string(info), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		t.Fatalf("decrypt push: %v", err)
	}
	end := bytes.LastIndexByte(plain, 0x02)
	if end < 0 || len(bytes.Trim(plain[end+1:], "\x00")) != 0 {
		t.Fatalf("push record has no final padding delimiter")
	}
	return plain[:end]
}

// TestEncryptPushRFC8291Vector reproduces the worked example of RFC 8291
// appendix A byte for byte.
func TestEncryptPushRFC8291Vector(t *testing.T) {
	plaintext := []byte("When I grow up, I want to be a watermelon")
	asPriv, err := ecdh.P256().NewPrivateKey(mustB64(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatalf("as private: %v", err)
	}
	uaPublic := mustB64(t, "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4")
	auth := mustB64(t, "BTBZMqHH6r4Tts7J_aSIgg")
	salt := mustB64(t, "DGv6ra1nlYgDCS1FRnbzlw")
	got, err := encryptPushWith(plaintext, uaPublic, auth, asPriv, salt)
	if err != nil {
		t.Fatalf("encryptPushWith: %v", err)
	}
	want := "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	if b64url(got) != want {
		t.Fatalf("encrypted body\n got  %s\n want %s", b64url(got), want)
	}
	uaPriv, err := ecdh.P256().NewPrivateKey(mustB64(t, "q1dXpw3UpT5VOmu_cf_v6ih07Aems3njxI-JWgLcM94"))
	if err != nil {
		t.Fatalf("ua private: %v", err)
	}
	if plain := decryptPush(t, got, uaPriv, auth); string(plain) != string(plaintext) {
		t.Fatalf("round trip = %q", plain)
	}
}

func TestEncryptPushRefusesOversizedPayload(t *testing.T) {
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	if _, err := encryptPush(make([]byte, pushRecordSize), ua.PublicKey().Bytes(), make([]byte, 16)); err == nil {
		t.Fatal("a payload over one record was encrypted")
	}
}

func TestVAPIDAuthorizationVerifies(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := priv.Bytes()
	key, err := parseVAPIDKey(b64url(raw))
	if err != nil {
		t.Fatalf("parseVAPIDKey: %v", err)
	}
	now := time.Unix(1_800_000_000, 0)
	header, err := vapidAuthorization(key, "https://fcm.googleapis.com/fcm/send/abc:def", "https://platform.example.ts.net", now)
	if err != nil {
		t.Fatalf("vapidAuthorization: %v", err)
	}
	rest, ok := strings.CutPrefix(header, "vapid t=")
	if !ok {
		t.Fatalf("header = %q", header)
	}
	token, k, ok := strings.Cut(rest, ", k=")
	if !ok || k != key.public {
		t.Fatalf("header key = %q, want %q", k, key.public)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d parts", len(parts))
	}
	var claims struct {
		Aud string `json:"aud"`
		Exp int64  `json:"exp"`
		Sub string `json:"sub"`
	}
	if err := json.Unmarshal(mustB64(t, parts[1]), &claims); err != nil {
		t.Fatalf("claims: %v", err)
	}
	if claims.Aud != "https://fcm.googleapis.com" || claims.Sub != "https://platform.example.ts.net" ||
		claims.Exp != now.Add(pushVAPIDTTL).Unix() {
		t.Fatalf("claims = %+v", claims)
	}
	sig := mustB64(t, parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r, s := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])
	if len(sig) != 64 || !ecdsa.Verify(&priv.PublicKey, digest[:], r, s) {
		t.Fatal("VAPID signature does not verify against the key")
	}
}

// pushService is a fake push service on TLS that records what it receives.
type pushService struct {
	srv    *httptest.Server
	status int
	got    chan *http.Request
	bodies chan []byte
}

func newPushService(t *testing.T, status int) *pushService {
	t.Helper()
	ps := &pushService{status: status, got: make(chan *http.Request, 10), bodies: make(chan []byte, 10)}
	ps.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		ps.got <- r
		ps.bodies <- body
		if ps.status == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "120")
		}
		w.WriteHeader(ps.status)
	}))
	t.Cleanup(ps.srv.Close)
	prev := pushTransport
	pushTransport = ps.srv.Client().Transport
	t.Cleanup(func() { pushTransport = prev })
	return ps
}

func (ps *pushService) wait(t *testing.T) (*http.Request, []byte) {
	t.Helper()
	select {
	case r := <-ps.got:
		return r, <-ps.bodies
	case <-time.After(testWaitBound(t)):
		t.Fatal("no push reached the push service")
		return nil, nil
	}
}

func (ps *pushService) none(t *testing.T) {
	t.Helper()
	select {
	case r := <-ps.got:
		t.Fatalf("unexpected push to %s", r.URL.Path)
	case <-time.After(200 * time.Millisecond):
	}
}

// browserKeys is a browser's subscription key pair and auth secret.
type browserKeys struct {
	priv *ecdh.PrivateKey
	auth []byte
}

func newBrowserKeys(t *testing.T) browserKeys {
	t.Helper()
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	return browserKeys{priv: priv, auth: auth}
}

func (b browserKeys) keys() PushKeys {
	return PushKeys{P256DH: b64url(b.priv.PublicKey().Bytes()), Auth: b64url(b.auth)}
}

func TestPushSubscribeValidates(t *testing.T) {
	o, _ := newWebhookOrchestrator(t, nil)
	ctx := context.Background()
	b := newBrowserKeys(t)
	for name, in := range map[string]PushSubscribeInput{
		"http endpoint": {Endpoint: "http://push.example.com/x", Keys: b.keys()},
		"no endpoint":   {Keys: b.keys()},
		"bad p256dh":    {Endpoint: "https://push.example.com/x", Keys: PushKeys{P256DH: "AAAA", Auth: b.keys().Auth}},
		"short auth":    {Endpoint: "https://push.example.com/x", Keys: PushKeys{P256DH: b.keys().P256DH, Auth: "AAAA"}},
		"bad event":     {Endpoint: "https://push.example.com/x", Keys: b.keys(), Events: &[]string{"sometimes"}},
		"no events":     {Endpoint: "https://push.example.com/x", Keys: b.keys(), Events: &[]string{}},
		"bad digest":    {Endpoint: "https://push.example.com/x", Keys: b.keys(), Digest: ptr("2m")},
		"bad project":   {Endpoint: "https://push.example.com/x", Keys: b.keys(), Projects: &[]string{"prj_missing"}},
	} {
		if _, _, err := o.SubscribePush(ctx, Person{}, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	if got := o.pushDevices(); len(got) != 0 {
		t.Fatalf("invalid subscriptions stored: %+v", got)
	}
}

func TestPushSubscribeIsIdempotentAndRedacted(t *testing.T) {
	o, _ := newWebhookOrchestrator(t, nil)
	ctx := context.Background()
	b := newBrowserKeys(t)
	endpoint := "https://push.example.com/send/subscriptionsecret"
	first, created, err := o.SubscribePush(ctx, Person{}, PushSubscribeInput{
		Endpoint: endpoint, Keys: b.keys(), Label: ptr("  Pixel   phone "), Origin: "https://box.example.ts.net",
	})
	if err != nil || !created {
		t.Fatalf("SubscribePush = %v created=%v", err, created)
	}
	if first.Label != "Pixel phone" || first.Endpoint != "https://push.example.com" ||
		strings.Join(first.Events, ",") != "needs_input,review,failed,bake_off_ready,agent_schedule,agent_waiting" || first.Origin != "https://box.example.ts.net" {
		t.Fatalf("device = %+v", first)
	}
	if _, err := o.UpdatePushDevice(ctx, Person{}, first.ID, PushDevicePatch{Events: &[]string{"needs_input"}, Digest: ptr("15m")}); err != nil {
		t.Fatalf("UpdatePushDevice: %v", err)
	}
	// The browser subscribes again on every visit: same device, routing
	// kept, keys renewed.
	again, created, err := o.SubscribePush(ctx, Person{}, PushSubscribeInput{Endpoint: endpoint, Keys: newBrowserKeys(t).keys()})
	if err != nil || created {
		t.Fatalf("resubscribe = %v created=%v", err, created)
	}
	if again.ID != first.ID || strings.Join(again.Events, ",") != "needs_input" || again.Digest != "15m" || again.Label != "Pixel phone" {
		t.Fatalf("resubscribed device = %+v", again)
	}
	info, err := o.PushInfo(ctx, Person{})
	if err != nil {
		t.Fatalf("PushInfo: %v", err)
	}
	if len(mustB64(t, info.PublicKey)) != 65 || len(info.Devices) != 1 {
		t.Fatalf("info = %+v", info)
	}
	raw, _ := json.Marshal(info)
	if strings.Contains(string(raw), "subscriptionsecret") || strings.Contains(string(raw), b.keys().Auth) {
		t.Fatalf("push info leaks the subscription: %s", raw)
	}
	// The key is stable across calls.
	if again, _ := o.PushInfo(ctx, Person{}); again.PublicKey != info.PublicKey {
		t.Fatal("VAPID key changed between calls")
	}
	if err := o.DeletePushDevice(ctx, Person{}, first.ID); err != nil {
		t.Fatalf("DeletePushDevice: %v", err)
	}
	if err := o.DeletePushDevice(ctx, Person{}, first.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete = %v", err)
	}
}

func TestPushDeliversEncryptedNeedsInput(t *testing.T) {
	ps := newPushService(t, http.StatusCreated)
	o, st := newWebhookOrchestrator(t, nil)
	ctx := context.Background()
	b := newBrowserKeys(t)
	dev, _, err := o.SubscribePush(ctx, Person{}, PushSubscribeInput{
		Endpoint: ps.srv.URL + "/push/abc", Keys: b.keys(), Origin: "https://box.example.ts.net",
	})
	if err != nil {
		t.Fatalf("SubscribePush: %v", err)
	}
	createWebhookTask(t, st, "tsk_push", model.TaskRunning)

	o.notifyWebhook("tsk_push", "run_1", "Hook task tsk_push", model.TaskNeedsInput, "")
	r, body := ps.wait(t)
	if r.URL.Path != "/push/abc" || r.Header.Get("Content-Encoding") != "aes128gcm" ||
		r.Header.Get("Urgency") != "high" || r.Header.Get("TTL") == "" {
		t.Fatalf("push request %s headers %v", r.URL.Path, r.Header)
	}
	if auth := r.Header.Get("Authorization"); !strings.HasPrefix(auth, "vapid t=") {
		t.Fatalf("Authorization = %q", auth)
	}
	var msg pushMessage
	if err := json.Unmarshal(decryptPush(t, body, b.priv, b.auth), &msg); err != nil {
		t.Fatalf("push payload: %v", err)
	}
	if msg.Path != "/tasks/tsk_push#approval" || msg.Event != "needs_input" || msg.TaskID != "tsk_push" ||
		!msg.Urgent || !strings.Contains(msg.Title, "Hook task tsk_push") || msg.Body == "" {
		t.Fatalf("push message = %+v", msg)
	}

	// The delivery log records it under the device id, and the device its
	// last success.
	pollUntil(t, func() bool {
		ds, _ := st.ListWebhookDeliveries(ctx, store.WebhookDeliveryFilter{Destination: dev.ID})
		return len(ds) == 1 && ds[0].State == model.WebhookDelivered
	})
	pollUntil(t, func() bool {
		devices := o.pushDevices()
		return len(devices) == 1 && devices[0].LastSuccessAt != nil
	})

	// review is subscribed by default too; done is not.
	o.notifyWebhook("tsk_push", "run_1", "Hook task tsk_push", model.TaskDone, "done")
	ps.none(t)
}

func TestPushGoneRemovesDevice(t *testing.T) {
	ps := newPushService(t, http.StatusGone)
	o, _ := newWebhookOrchestrator(t, nil)
	ctx := context.Background()
	dev, _, err := o.SubscribePush(ctx, Person{}, PushSubscribeInput{Endpoint: ps.srv.URL + "/push/old", Keys: newBrowserKeys(t).keys()})
	if err != nil {
		t.Fatalf("SubscribePush: %v", err)
	}
	res, err := o.TestPushDevice(ctx, Person{}, dev.ID)
	if err != nil {
		t.Fatalf("TestPushDevice: %v", err)
	}
	if res.OK || res.Status != http.StatusGone || !strings.Contains(res.Error, "expired") {
		t.Fatalf("test result = %+v", res)
	}
	ps.wait(t)
	if got := o.pushDevices(); len(got) != 0 {
		t.Fatalf("expired device kept: %+v", got)
	}
}

func TestSendPushStatuses(t *testing.T) {
	for _, tc := range []struct {
		status    int
		ok        bool
		retryable bool
		gone      bool
	}{
		{http.StatusCreated, true, false, false},
		{http.StatusNotFound, false, false, true},
		{http.StatusTooManyRequests, false, true, false},
		{http.StatusBadGateway, false, true, false},
		{http.StatusForbidden, false, false, false},
		{http.StatusRequestEntityTooLarge, false, false, false},
	} {
		ps := newPushService(t, tc.status)
		o, _ := newWebhookOrchestrator(t, nil)
		b := newBrowserKeys(t)
		dev := model.PushDevice{ID: "psh_x", Endpoint: ps.srv.URL + "/push/secretpath", P256DH: b.keys().P256DH, Auth: b.keys().Auth}
		res := o.sendPush(context.Background(), dev, []byte(`{"title":"t"}`))
		if (res.err == nil) != tc.ok || res.retryable != tc.retryable || res.gone != tc.gone || res.status != tc.status {
			t.Errorf("%d: result = %+v", tc.status, res)
		}
		if tc.status == http.StatusTooManyRequests && res.retryAfter != 2*time.Minute {
			t.Errorf("429 retryAfter = %v", res.retryAfter)
		}
		if res.err != nil && strings.Contains(res.err.Error(), "secretpath") {
			t.Errorf("%d: error leaks the endpoint: %v", tc.status, res.err)
		}
	}
}

func TestPushSubjectPrefersHTTPSOrigin(t *testing.T) {
	o, _ := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.PublicURL = "https://public.example.com"
	})
	for origin, want := range map[string]string{
		"https://box.example.ts.net": "https://box.example.ts.net",
		"http://127.0.0.1:8789":      "https://public.example.com",
		"https://localhost:8789":     "https://public.example.com",
		"":                           "https://public.example.com",
	} {
		if got := o.pushSubject(model.PushDevice{Origin: origin}); got != want {
			t.Errorf("origin %q: subject = %q, want %q", origin, got, want)
		}
	}
	bare, _ := newWebhookOrchestrator(t, nil)
	if got := bare.pushSubject(model.PushDevice{}); got != pushFallbackSubject {
		t.Errorf("no https origin: subject = %q", got)
	}
}

// A renewed subscription (pushsubscriptionchange) names the device it
// replaces: the new endpoint takes over its label and routing, and the old
// device goes.
func TestPushRenewalReplacesDevice(t *testing.T) {
	o, _ := newWebhookOrchestrator(t, nil)
	ctx := context.Background()
	old, _, err := o.SubscribePush(ctx, Person{}, PushSubscribeInput{
		Endpoint: "https://push.example.com/send/old", Keys: newBrowserKeys(t).keys(),
		Label: ptr("Phone"), Events: &[]string{"needs_input"}, Digest: ptr("10m"),
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	for _, replaces := range []string{"https://push.example.com/send/old", ""} {
		if replaces == "" {
			replaces = old.ID
		}
		renewed, created, err := o.SubscribePush(ctx, Person{}, PushSubscribeInput{
			Endpoint: "https://push.example.com/send/new-" + strings.TrimPrefix(old.ID, pushDevicePrefix),
			Keys:     newBrowserKeys(t).keys(), Replaces: replaces,
		})
		if err != nil || !created {
			t.Fatalf("renew (replaces %q) = %v created=%v", replaces, err, created)
		}
		if renewed.Label != "Phone" || strings.Join(renewed.Events, ",") != "needs_input" || renewed.Digest != "10m" {
			t.Fatalf("renewed device = %+v", renewed)
		}
		devices := o.pushDevices()
		if len(devices) != 1 || devices[0].ID != renewed.ID {
			t.Fatalf("devices after renewal = %+v", devices)
		}
		old = renewed
	}
	// A replaces that names nothing is a plain new device.
	other, created, err := o.SubscribePush(ctx, Person{}, PushSubscribeInput{
		Endpoint: "https://push.example.com/send/other", Keys: newBrowserKeys(t).keys(), Replaces: "psh_unknown",
	})
	if err != nil || !created || other.Label != "Browser" || len(o.pushDevices()) != 2 {
		t.Fatalf("unrelated subscribe = %+v created=%v err=%v", other, created, err)
	}
}
