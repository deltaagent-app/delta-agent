package orchestrator

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/secretbox"
)

// TestVoiceOfflineGoesWithoutALockedKey: doctor cannot open a key locked
// under token_sha256, so its test goes without the key and says it could not
// check it, rather than calling the endpoint's refusal a failure. With
// [server] token the key opens and is sent.
func TestVoiceOfflineGoesWithoutALockedKey(t *testing.T) {
	const key = "sk-sealed-123456"
	var mu sync.Mutex
	var auths []string
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		mu.Lock()
		auths = append(auths, auth)
		mu.Unlock()
		if auth != key {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"no key"}`)
			return
		}
		_, _ = io.WriteString(w, `{"text":""}`)
	}))
	defer engine.Close()
	last := func() string {
		mu.Lock()
		defer mu.Unlock()
		return auths[len(auths)-1]
	}

	ctx := t.Context()
	st := newTestStore(t)
	dir := filepath.Dir(st.Path())
	const token = "operator-token-for-voice"
	box, err := secretbox.Load(filepath.Join(dir, secretbox.KeyFile), token)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(engine.URL)
	raw, _ := json.Marshal(voiceKeyRecord{Key: key, Origin: voiceOrigin(u)})
	sealed, err := box.Seal(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetAuthSecret(ctx, voiceKeyName, sealed); err != nil {
		t.Fatal(err)
	}

	cfg := config.Defaults()
	cfg.Server.DB = st.Path()
	cfg.Storage.DataDir = dir
	sum := sha256.Sum256([]byte(token))
	cfg.Server.TokenSHA256 = hex.EncodeToString(sum[:])
	cfg.Voice = config.VoiceConfig{TranscribeURL: engine.URL + "/v1/audio/transcriptions"}

	res, err := TestVoiceOffline(ctx, cfg, st)
	if err != nil || res.OK || !res.KeyUnchecked || !res.Reached || res.Status != 0 || last() != "" {
		t.Fatalf("locked: %+v, %v, auth %q", res, err, last())
	}

	cfg.Server.TokenSHA256, cfg.Server.Token = "", token
	res, err = TestVoiceOffline(ctx, cfg, st)
	if err != nil || !res.OK || res.KeyUnchecked || last() != key {
		t.Fatalf("token: %+v, %v, auth %q", res, err, last())
	}
}
