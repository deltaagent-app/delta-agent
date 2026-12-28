package api

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// pushedMessage is the part of a push the service worker answers from.
type pushedMessage struct {
	TaskID string `json:"task_id"`
	Path   string `json:"path"`
	Dialog *struct {
		ID      string `json:"id"`
		Actions []struct {
			Option int    `json:"option"`
			Label  string `json:"label"`
		} `json:"actions"`
	} `json:"dialog"`
}

// subscribeTestPush registers a push device whose push service is a local
// TLS server the server does not trust: every delivery stays pending in the
// log, which records the plaintext message.
func subscribeTestPush(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	service := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(service.Close)
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	var device struct {
		ID string `json:"id"`
	}
	code := doJSON(t, "POST", srv.URL+"/api/push/devices", map[string]any{
		"endpoint": service.URL + "/push/phone",
		"keys": map[string]string{
			"p256dh": base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes()),
			"auth":   base64.RawURLEncoding.EncodeToString(auth),
		},
		"label": "Android · Chrome",
	}, &device)
	if code != http.StatusCreated || device.ID == "" {
		t.Fatalf("subscribe = %d %+v", code, device)
	}
	return device.ID
}

// waitPushMessage returns the needs_input push the device was sent for the
// task.
func waitPushMessage(t *testing.T, srv *httptest.Server, device, taskID string) pushedMessage {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var out struct {
			Deliveries []struct {
				Event   string          `json:"event"`
				Format  string          `json:"format"`
				Payload json.RawMessage `json:"payload"`
			} `json:"deliveries"`
		}
		doJSON(t, "GET", srv.URL+"/api/webhooks/deliveries?destination="+device+"&task_id="+taskID, nil, &out)
		for _, d := range out.Deliveries {
			if d.Event != "needs_input" || d.Format != "webpush" {
				continue
			}
			var msg pushedMessage
			if err := json.Unmarshal(d.Payload, &msg); err != nil {
				t.Fatalf("push payload %s: %v", d.Payload, err)
			}
			return msg
		}
		if time.Now().After(deadline) {
			t.Fatalf("no needs_input push for %s: %+v", taskID, out.Deliveries)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// answerLikeServiceWorker sends the request web/public/sw.js sends when an
// answer button is tapped: same origin, JSON, the dialog id and option.
func answerLikeServiceWorker(t *testing.T, srv *httptest.Server, taskID, dialogID string, option int) (int, errBody) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"dialog_id": dialogID, "option": option})
	req, err := http.NewRequest("POST", srv.URL+"/api/tasks/"+taskID+"/answer", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Origin", srv.URL)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var eb errBody
	if resp.StatusCode != http.StatusOK {
		_ = json.NewDecoder(resp.Body).Decode(&eb)
	}
	return resp.StatusCode, eb
}

func TestPushAnswerButtonAnswersThePermissionPrompt(t *testing.T) {
	srv, fake, _ := testServerWithHerdr(t)
	device := subscribeTestPush(t, srv)
	started := startBlockedOn(t, srv, fake, newFakeDialog("Do you want to proceed?", "Yes", "Yes, and don't ask again", "No"))

	msg := waitPushMessage(t, srv, device, started.ID)
	if msg.TaskID != started.ID || msg.Path != "/tasks/"+started.ID+"#approval" || msg.Dialog == nil {
		t.Fatalf("push = %+v, want the task's dialog", msg)
	}
	if msg.Dialog.ID != fakeDialogID(t, fake) {
		t.Fatalf("push dialog id = %q, want %q", msg.Dialog.ID, fakeDialogID(t, fake))
	}
	// "Yes, and don't ask again" grants more than this request: only the
	// app offers it.
	if len(msg.Dialog.Actions) != 2 ||
		msg.Dialog.Actions[0].Option != 0 || msg.Dialog.Actions[0].Label != "Yes" ||
		msg.Dialog.Actions[1].Option != 2 || msg.Dialog.Actions[1].Label != "No" {
		t.Fatalf("push actions = %+v, want Yes (0) and No (2)", msg.Dialog.Actions)
	}

	no := msg.Dialog.Actions[1]
	if code, eb := answerLikeServiceWorker(t, srv, started.ID, msg.Dialog.ID, no.Option); code != http.StatusOK {
		t.Fatalf("answer from the notification = %d %+v", code, eb)
	}
	if got := fake.answer(); got != "No" {
		t.Fatalf("dialog answered %q, want No", got)
	}
}

func TestPushAnswerButtonOnAStaleDialogIsRefused(t *testing.T) {
	srv, fake, _ := testServerWithHerdr(t)
	device := subscribeTestPush(t, srv)
	started := startBlockedOn(t, srv, fake, newFakeDialog("Allow external imports?", "No, disable", "Yes, allow"))

	msg := waitPushMessage(t, srv, device, started.ID)
	if msg.Dialog == nil || len(msg.Dialog.Actions) != 2 || msg.Dialog.Actions[1].Label != "Yes, allow" {
		t.Fatalf("push dialog = %+v, want both options of a two-option prompt", msg.Dialog)
	}

	// The agent moved on before the button was tapped.
	fake.showDialog(newFakeDialog("Do you want to delete build/?", "Yes", "No"))
	code, eb := answerLikeServiceWorker(t, srv, started.ID, msg.Dialog.ID, msg.Dialog.Actions[1].Option)
	if code != http.StatusConflict || eb.Error.Code != "dialog_changed" {
		t.Fatalf("stale answer = %d %+v, want 409 dialog_changed", code, eb)
	}
	if keys := fake.sentKeys(); len(keys) != 0 {
		t.Fatalf("keys were sent to a dialog the notification did not show: %v", keys)
	}
}
