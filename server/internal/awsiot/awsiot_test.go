package awsiot

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/display"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
)

// call is one request the SDK made.
type call struct {
	Method, Path, Query, Body string
	Signed                    bool
}

// fakeDataPlane answers like the data endpoint of AWS IoT Core (REST with JSON bodies) and
// keeps what it was asked.
type fakeDataPlane struct {
	mu     sync.Mutex
	calls  []call
	answer func(c call) (status int, errorType, body string)
}

func (f *fakeDataPlane) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	c := call{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Body: string(raw),
		Signed: strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ")}
	f.mu.Lock()
	f.calls = append(f.calls, c)
	answer := f.answer
	f.mu.Unlock()
	status, errorType, body := answer(c)
	w.Header().Set("Content-Type", "application/json")
	if errorType != "" {
		w.Header().Set("x-amzn-ErrorType", errorType)
	}
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func (f *fakeDataPlane) last() call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[len(f.calls)-1]
}

func newLink(t *testing.T) (*fakeDataPlane, *Link) {
	t.Helper()
	fake := &fakeDataPlane{answer: func(call) (int, string, string) { return http.StatusOK, "", `{}` }}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	link, err := New(context.Background(), &config.Config{AWSRegion: "eu-central-1", IoTDataEndpoint: server.URL},
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider("test", "test", "")))
	if err != nil {
		t.Fatal(err)
	}
	return fake, link
}

func TestPublish(t *testing.T) {
	fake, link := newLink(t)
	ctx := context.Background()
	payload := `{"schema_version":"t5.display.v1","emoji":"thirsty"}`
	if err := link.Publish(ctx, "plantie-test/display/Plantiemoji-000042", []byte(payload)); err != nil {
		t.Fatal(err)
	}
	// QoS 1, not retained, the payload untouched, signed with the configured credentials.
	c := fake.last()
	if c.Method != http.MethodPost || c.Path != "/topics/plantie-test/display/Plantiemoji-000042" || !strings.Contains(c.Query, "qos=1") ||
		strings.Contains(c.Query, "retain=true") || c.Body != payload || !c.Signed {
		t.Errorf("publish request = %+v", c)
	}

	// Never to a filter or a reserved topic, whatever the caller passes.
	before := len(fake.calls)
	for _, topic := range []string{"", "/plantie-test/display/x", "plantie-test/display/", "plantie-test/display/+", "plantie-test/#",
		"$aws/things/x/shadow/update", strings.Repeat("t", 257)} {
		if err := link.Publish(ctx, topic, []byte(`{}`)); err == nil {
			t.Errorf("published to %q", topic)
		}
	}
	if len(fake.calls) != before {
		t.Error("a refused topic reached the endpoint")
	}

	// A refusal by AWS is an error, and it is not retried here: the caller has its own pace.
	fake.answer = func(call) (int, string, string) {
		return http.StatusForbidden, "ForbiddenException", `{"message":"not allowed"}`
	}
	before = len(fake.calls)
	if err := link.Publish(ctx, "plantie-test/display/Plantiemoji-000042", []byte(`{}`)); err == nil {
		t.Error("a refused publish gave no error")
	}
	fake.answer = func(call) (int, string, string) {
		return http.StatusInternalServerError, "InternalFailureException", `{"message":"try later"}`
	}
	if err := link.Publish(ctx, "plantie-test/display/Plantiemoji-000042", []byte(`{}`)); err == nil {
		t.Error("a failed publish gave no error")
	}
	if n := len(fake.calls) - before; n != 2 {
		t.Errorf("%d requests for two publishes: the SDK retried", n)
	}
}

func TestShadows(t *testing.T) {
	fake, link := newLink(t)
	ctx := context.Background()
	const thing, name = "Plantiemoji-000042", "plantie-test-display"

	fake.answer = func(call) (int, string, string) {
		return http.StatusNotFound, "ResourceNotFoundException", `{"message":"No shadow exists with name: 'plantie-test-display'"}`
	}
	if _, err := link.Shadow(ctx, thing, name); !errors.Is(err, display.ErrNoShadow) {
		t.Fatalf("a shadow that does not exist: %v", err)
	}
	if c := fake.last(); c.Method != http.MethodGet || c.Path != "/things/"+thing+"/shadow" || c.Query != "name="+name || !c.Signed {
		t.Errorf("get request = %+v", c)
	}

	fake.answer = func(call) (int, string, string) {
		return http.StatusOK, "", `{"state":{"desired":{"display":{"revision":4,"emoji":"thirsty"}},
			"reported":{"apply_result":{"revision":3,"status":"written"}},"delta":{"display":{"revision":4}}},
			"metadata":{},"version":17,"timestamp":1795168800}`
	}
	doc, err := link.Shadow(ctx, thing, name)
	if err != nil {
		t.Fatal(err)
	}
	desired, _ := doc.Desired["display"].(map[string]any)
	report, _ := doc.Reported["apply_result"].(map[string]any)
	if doc.Version != 17 || desired["revision"] != 4.0 || desired["emoji"] != "thirsty" || report["status"] != "written" {
		t.Errorf("document = %+v", doc)
	}
	// A shadow that only has a reported part.
	fake.answer = func(call) (int, string, string) {
		return http.StatusOK, "", `{"state":{"reported":{"bootstrap":true}},"version":1}`
	}
	if doc, err := link.Shadow(ctx, thing, name); err != nil || doc.Version != 1 || doc.Desired["display"] != nil {
		t.Errorf("a shadow without desired: %+v, %v", doc, err)
	}
	fake.answer = func(call) (int, string, string) { return http.StatusOK, "", `{"state":{}}` }
	if _, err := link.Shadow(ctx, thing, name); err == nil {
		t.Error("a document without a version was accepted")
	}

	// An update against a version: the state goes out as it is, nulls included (a null
	// removes a key), with the version to compare.
	fake.answer = func(call) (int, string, string) { return http.StatusOK, "", `{"state":{},"version":18}` }
	state := json.RawMessage(`{"desired":{"display":{"revision":5,"emoji":null,"status":"inactive"}}}`)
	if err := link.UpdateShadow(ctx, thing, name, state, 17); err != nil {
		t.Fatal(err)
	}
	c := fake.last()
	var sent struct {
		State   json.RawMessage `json:"state"`
		Version *int64          `json:"version"`
	}
	if err := json.Unmarshal([]byte(c.Body), &sent); err != nil {
		t.Fatal(err)
	}
	if c.Method != http.MethodPost || c.Path != "/things/"+thing+"/shadow" || c.Query != "name="+name || sent.Version == nil ||
		*sent.Version != 17 || !strings.Contains(string(sent.State), `"emoji":null`) {
		t.Errorf("update request = %+v", c)
	}
	// Without a version (creating the shadow) none is sent.
	if err := link.UpdateShadow(ctx, thing, name, json.RawMessage(`{"reported":{"bootstrap":true}}`), 0); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fake.last().Body, "version") {
		t.Errorf("an unconditional update carried a version: %s", fake.last().Body)
	}
	fake.answer = func(call) (int, string, string) {
		return http.StatusConflict, "ConflictException", `{"message":"Version conflict"}`
	}
	if err := link.UpdateShadow(ctx, thing, name, state, 17); !errors.Is(err, display.ErrShadowConflict) {
		t.Errorf("a version conflict: %v", err)
	}
}

func TestTheEndpointIsRequired(t *testing.T) {
	if _, err := New(context.Background(), &config.Config{AWSRegion: "eu-central-1"}); err == nil {
		t.Error("a link without an endpoint was built")
	}
}
