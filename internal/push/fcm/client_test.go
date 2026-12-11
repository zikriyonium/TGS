package fcm

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/push"
)

var bg = context.Background()

var testNow = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

const sendPath = "/v1/projects/test-project/messages:send"

func newKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func credentialsJSON(t *testing.T, key *rsa.PrivateKey, tokenURI string) []byte {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]string{
		"type":         "service_account",
		"project_id":   "test-project",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email": "sender@test-project.iam.example.com",
		"token_uri":    tokenURI,
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

type fakeFCM struct {
	t   *testing.T
	srv *httptest.Server
	pub *rsa.PublicKey

	mu           sync.Mutex
	tokenCalls   int
	current      string
	claims       map[string]any
	sends        []map[string]any
	sendStatus   int
	sendBody     string
	rejectBearer int
}

func newFakeFCM(t *testing.T, key *rsa.PrivateKey) *fakeFCM {
	t.Helper()
	f := &fakeFCM{t: t, pub: &key.PublicKey, sendStatus: http.StatusOK, sendBody: `{"name":"projects/test-project/messages/1"}`}
	mux := http.NewServeMux()

	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil || r.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		parts := strings.Split(r.Form.Get("assertion"), ".")
		if len(parts) != 3 {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		sig, err := base64.RawURLEncoding.DecodeString(parts[2])
		sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		if err != nil || rsa.VerifyPKCS1v15(f.pub, crypto.SHA256, sum[:], sig) != nil {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		raw, err := base64.RawURLEncoding.DecodeString(parts[1])
		var claims map[string]any
		if err != nil || json.Unmarshal(raw, &claims) != nil {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}

		f.mu.Lock()
		f.tokenCalls++
		f.current = fmt.Sprintf("access-%d", f.tokenCalls)
		f.claims = claims
		token := f.current
		f.mu.Unlock()
		_, _ = fmt.Fprintf(w, `{"access_token":%q,"expires_in":3600,"token_type":"Bearer"}`, token)
	})

	mux.HandleFunc("POST "+sendPath, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.rejectBearer > 0 {
			f.rejectBearer--
			http.Error(w, `{"error":{"code":401}}`, http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+f.current || f.current == "" {
			http.Error(w, `{"error":{"code":401}}`, http.StatusUnauthorized)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, `{}`, http.StatusBadRequest)
			return
		}
		f.sends = append(f.sends, body)
		w.WriteHeader(f.sendStatus)
		_, _ = w.Write([]byte(f.sendBody))
	})

	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeFCM) client(t *testing.T, key *rsa.PrivateKey, clk clock.Clock) *Client {
	t.Helper()
	c, err := New(Config{CredentialsJSON: credentialsJSON(t, key, f.srv.URL+"/token"), Endpoint: f.srv.URL, AllowInsecureHTTP: true}, clk)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return c
}

func (f *fakeFCM) respond(status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sendStatus, f.sendBody = status, body
}

func (f *fakeFCM) sendCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sends)
}

func goodMessage() push.Message {
	return push.Message{
		Token: "device-token-1",
		Title: "Critical alert at Reoti",
		Body:  "Temperature is below the safe level: 2.0 °C",
		Data:  map[string]string{"alert_id": "a1", "station_id": "s1"},
		TTL:   6 * time.Hour,
	}
}

func TestSendBuildsTheRequest(t *testing.T) {
	key := newKey(t)
	f := newFakeFCM(t, key)
	c := f.client(t, key, clock.NewFake(testNow))

	if err := c.Send(bg, goodMessage()); err != nil {
		t.Fatalf("Send() error = %v", err)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sends) != 1 {
		t.Fatalf("sends = %d, want 1", len(f.sends))
	}
	message, _ := f.sends[0]["message"].(map[string]any)
	notification, _ := message["notification"].(map[string]any)
	data, _ := message["data"].(map[string]any)
	android, _ := message["android"].(map[string]any)
	if message["token"] != "device-token-1" || notification["title"] != "Critical alert at Reoti" ||
		notification["body"] != "Temperature is below the safe level: 2.0 °C" ||
		data["alert_id"] != "a1" || android["priority"] != "HIGH" || android["ttl"] != "21600s" {
		t.Fatalf("unexpected request body: %v", f.sends[0])
	}

	if f.claims["iss"] != "sender@test-project.iam.example.com" || f.claims["scope"] != scope || f.claims["aud"] != f.srv.URL+"/token" {
		t.Fatalf("unexpected sign-in claims: %v", f.claims)
	}
	iat, _ := f.claims["iat"].(float64)
	exp, _ := f.claims["exp"].(float64)
	if int64(iat) != testNow.Unix() || int64(exp-iat) != 3600 {
		t.Fatalf("iat=%v exp=%v; the sign-in request must be valid for one hour", iat, exp)
	}
}

func TestMessageWithoutDataOrTTL(t *testing.T) {
	key := newKey(t)
	f := newFakeFCM(t, key)
	c := f.client(t, key, nil)

	m := goodMessage()
	m.Data, m.TTL = nil, 0
	if err := c.Send(bg, m); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	message, _ := f.sends[0]["message"].(map[string]any)
	android, _ := message["android"].(map[string]any)
	if _, has := message["data"]; has {
		t.Error("an empty data map must not be sent")
	}
	if _, has := android["ttl"]; has {
		t.Error("a zero TTL must not be sent")
	}
}

func TestAccessTokenIsCachedAndRenewed(t *testing.T) {
	key := newKey(t)
	f := newFakeFCM(t, key)
	clk := clock.NewFake(testNow)
	c := f.client(t, key, clk)

	for i := 0; i < 3; i++ {
		if err := c.Send(bg, goodMessage()); err != nil {
			t.Fatal(err)
		}
	}
	if f.tokenCalls != 1 {
		t.Fatalf("token requests = %d, want 1 (the token must be cached)", f.tokenCalls)
	}

	clk.Advance(2 * time.Hour)
	if err := c.Send(bg, goodMessage()); err != nil {
		t.Fatal(err)
	}
	if f.tokenCalls != 2 {
		t.Fatalf("token requests = %d, want 2 after the token expired", f.tokenCalls)
	}
}

func TestARefusedAccessTokenIsReplacedOnce(t *testing.T) {
	key := newKey(t)
	f := newFakeFCM(t, key)
	c := f.client(t, key, nil)

	f.mu.Lock()
	f.rejectBearer = 1
	f.mu.Unlock()
	if err := c.Send(bg, goodMessage()); err != nil {
		t.Fatalf("a refused token must be replaced and the send repeated: %v", err)
	}
	if f.tokenCalls != 2 || f.sendCount() != 1 {
		t.Fatalf("token requests = %d, sends = %d; want 2 and 1", f.tokenCalls, f.sendCount())
	}

	f.mu.Lock()
	f.rejectBearer = 5
	f.mu.Unlock()
	err := c.Send(bg, goodMessage())
	if apperr.CodeOf(err) != "push_credentials_invalid" || !push.Retryable(err) {
		t.Fatalf("a token that stays refused: %v", err)
	}
}

func TestErrorClassification(t *testing.T) {
	unregistered := `{"error":{"code":404,"message":"Requested entity was not found.","status":"NOT_FOUND","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"UNREGISTERED"}]}}`
	badToken := `{"error":{"code":400,"message":"The registration token is not a valid FCM registration token","status":"INVALID_ARGUMENT","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"INVALID_ARGUMENT"}]}}`
	badField := `{"error":{"code":400,"message":"Invalid value at 'message.data[0].value'","status":"INVALID_ARGUMENT"}}`

	tests := []struct {
		name      string
		status    int
		body      string
		code      string
		kind      apperr.Kind
		retryable bool
	}{
		{"unregistered", 404, unregistered, "push_token_invalid", apperr.KindNotFound, false},
		{"not found without a body", 404, ``, "push_token_invalid", apperr.KindNotFound, false},
		{"invalid registration token", 400, badToken, "push_token_invalid", apperr.KindNotFound, false},
		{"invalid message", 400, badField, "push_rejected", apperr.KindInvalid, false},
		{"forbidden", 403, `{"error":{"status":"PERMISSION_DENIED"}}`, "push_credentials_invalid", apperr.KindInternal, true},
		{"sender mismatch", 403, `{"error":{"details":[{"errorCode":"SENDER_ID_MISMATCH"}]}}`, "push_credentials_invalid", apperr.KindInternal, true},
		{"quota", 429, `{"error":{"status":"RESOURCE_EXHAUSTED"}}`, "push_quota_exceeded", apperr.KindUnavailable, true},
		{"internal", 500, `{"error":{"status":"INTERNAL"}}`, "push_unavailable", apperr.KindUnavailable, true},
		{"unavailable", 503, `not json`, "push_unavailable", apperr.KindUnavailable, true},
		{"teapot", 418, ``, "push_unexpected_status", apperr.KindInternal, true},
	}

	key := newKey(t)
	f := newFakeFCM(t, key)
	c := f.client(t, key, nil)
	for _, tt := range tests {
		f.respond(tt.status, tt.body)
		err := c.Send(bg, goodMessage())
		if apperr.CodeOf(err) != tt.code || apperr.KindOf(err) != tt.kind || push.Retryable(err) != tt.retryable {
			t.Errorf("%s: err = %v (code %q), want %s/%s retryable=%v", tt.name, err, apperr.CodeOf(err), tt.kind, tt.code, tt.retryable)
		}
	}
	if !push.IsTokenInvalid(classify(404, nil)) || classify(200, nil) != nil {
		t.Error("classify() is wrong for 404 and 200")
	}
}

func TestInvalidMessagesAreRefusedWithoutARequest(t *testing.T) {
	key := newKey(t)
	f := newFakeFCM(t, key)
	c := f.client(t, key, nil)

	mutations := map[string]func(m *push.Message){
		"no token":         func(m *push.Message) { m.Token = "" },
		"token with space": func(m *push.Message) { m.Token = "device token" },
		"huge token":       func(m *push.Message) { m.Token = strings.Repeat("a", 4097) },
		"no title":         func(m *push.Message) { m.Title = "" },
		"long title":       func(m *push.Message) { m.Title = strings.Repeat("t", 201) },
		"no body":          func(m *push.Message) { m.Body = "" },
		"long body":        func(m *push.Message) { m.Body = strings.Repeat("b", 1001) },
		"reserved key":     func(m *push.Message) { m.Data = map[string]string{"google.x": "1"} },
		"gcm key":          func(m *push.Message) { m.Data = map[string]string{"gcm_x": "1"} },
		"from key":         func(m *push.Message) { m.Data = map[string]string{"from": "1"} },
		"empty key":        func(m *push.Message) { m.Data = map[string]string{"": "1"} },
		"long value":       func(m *push.Message) { m.Data = map[string]string{"k": strings.Repeat("v", 1001)} },
		"negative ttl":     func(m *push.Message) { m.TTL = -time.Second },
		"ttl over 4 weeks": func(m *push.Message) { m.TTL = 29 * 24 * time.Hour },
		"payload too large": func(m *push.Message) {
			m.Data = map[string]string{}
			for i := 0; i < 5; i++ {
				m.Data[fmt.Sprintf("key%d", i)] = strings.Repeat("v", 900)
			}
		},
	}
	for name, mutate := range mutations {
		m := goodMessage()
		mutate(&m)
		if err := c.Send(bg, m); apperr.CodeOf(err) != push.CodeRejected || push.Retryable(err) {
			t.Errorf("%s: err = %v, want a permanent push_rejected", name, err)
		}
	}
	if f.sendCount() != 0 || f.tokenCalls != 0 {
		t.Fatalf("an invalid message must not cause any request: sends=%d token requests=%d", f.sendCount(), f.tokenCalls)
	}
}

func TestUnreachableServiceIsUnavailable(t *testing.T) {
	key := newKey(t)
	c, err := New(Config{
		CredentialsJSON:   credentialsJSON(t, key, "http://127.0.0.1:1/token"),
		Endpoint:          "http://127.0.0.1:1",
		AllowInsecureHTTP: true,
		Timeout:           2 * time.Second,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = c.Send(bg, goodMessage())
	if apperr.KindOf(err) != apperr.KindUnavailable || !push.Retryable(err) {
		t.Fatalf("err = %v, want a retryable unavailable error", err)
	}
	if strings.Contains(err.Error(), "device-token-1") {
		t.Fatalf("the error leaks the device token: %v", err)
	}
}

func TestNewValidation(t *testing.T) {
	key := newKey(t)
	good := credentialsJSON(t, key, "https://oauth2.example.com/token")
	if _, err := New(Config{CredentialsJSON: good}, nil); err != nil {
		t.Fatalf("valid credentials were rejected: %v", err)
	}

	with := func(mutate func(m map[string]string)) []byte {
		var m map[string]string
		if err := json.Unmarshal(good, &m); err != nil {
			t.Fatal(err)
		}
		mutate(m)
		raw, _ := json.Marshal(m)
		return raw
	}

	bad := map[string]Config{
		"not JSON":             {CredentialsJSON: []byte("nope")},
		"empty":                {},
		"wrong type":           {CredentialsJSON: with(func(m map[string]string) { m["type"] = "authorized_user" })},
		"no project":           {CredentialsJSON: with(func(m map[string]string) { m["project_id"] = "" })},
		"project with a slash": {CredentialsJSON: with(func(m map[string]string) { m["project_id"] = "a/../b" })},
		"project of dots":      {CredentialsJSON: with(func(m map[string]string) { m["project_id"] = ".." })},
		"no client e-mail":     {CredentialsJSON: with(func(m map[string]string) { m["client_email"] = "" })},
		"key not PEM":          {CredentialsJSON: with(func(m map[string]string) { m["private_key"] = "secret-key-text" })},
		"key garbage":          {CredentialsJSON: with(func(m map[string]string) { m["private_key"] = "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n" })},
		"plain http token URI": {CredentialsJSON: with(func(m map[string]string) { m["token_uri"] = "http://oauth2.example.com/token" })},
		"plain http endpoint":  {CredentialsJSON: good, Endpoint: "http://fcm.example.com"},
		"relative endpoint":    {CredentialsJSON: good, Endpoint: "/fcm"},
		"negative timeout":     {CredentialsJSON: good, Timeout: -time.Second},
	}
	for name, cfg := range bad {
		_, err := New(cfg, nil)
		if apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("%s: err = %v, want invalid", name, err)
			continue
		}
		if strings.Contains(err.Error(), "secret-key-text") || strings.Contains(err.Error(), "BEGIN PRIVATE KEY") {
			t.Errorf("%s: the error leaks key material: %v", name, err)
		}
	}

	noURI := with(func(m map[string]string) { delete(m, "token_uri") })
	if _, err := New(Config{CredentialsJSON: noURI}, nil); err != nil {
		t.Errorf("a missing token_uri must select the default: %v", err)
	}
}
