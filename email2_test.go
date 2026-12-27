package main

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"google.golang.org/api/gmail/v1"
)

func b64(s string) string { return base64.URLEncoding.EncodeToString([]byte(s)) }

func testConfig() *Config {
	cfg := &Config{Labels: []Label{
		{Name: "Work", Description: "work"},
		{Name: "Finance", Description: "banks"},
	}}
	cfg.applyDefaults()
	if err := cfg.validate(); err != nil {
		panic(err)
	}
	return cfg
}

func TestExtractBodyPrefersPlain(t *testing.T) {
	p := &gmail.MessagePart{MimeType: "multipart/alternative", Parts: []*gmail.MessagePart{
		{MimeType: "text/html", Body: &gmail.MessagePartBody{Data: b64("<p>html</p>")}},
		{MimeType: "text/plain", Body: &gmail.MessagePartBody{Data: b64("Olá   mundo\r\n\r\n\r\nfim")}},
		{MimeType: "application/pdf", Filename: "a.pdf", Body: &gmail.MessagePartBody{Data: b64("PDF")}},
	}}
	if got, want := extractBody(p), "Olá mundo\n\nfim"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestExtractBodyHTMLFallback(t *testing.T) {
	h := `<html><head><style>p{}</style></head><body><p>Fatura &amp; boleto</p><script>x()</script><div>Vence amanhã</div></body></html>`
	p := &gmail.MessagePart{MimeType: "text/html", Body: &gmail.MessagePartBody{Data: b64(h)}}
	got := extractBody(p)
	if got != "Fatura & boleto\nVence amanhã" {
		t.Fatalf("got %q", got)
	}
}

func TestDecodeBodyLatin1(t *testing.T) {
	raw := []byte{'a', 0xe7, 0xe3, 'o'} // "ação" in ISO-8859-1
	got := decodeBody(&gmail.MessagePartBody{Data: base64.RawURLEncoding.EncodeToString(raw)})
	if got != "açào" && got != "ação" {
		t.Fatalf("got %q", got)
	}
}

func TestRequestParamsJSON(t *testing.T) {
	cfg := testConfig()
	e := &Email{ID: "18c0ffee", From: "bank@x.com", Subject: "Your invoice", Body: strings.Repeat("a", 200_000) + "END-OF-BODY"}
	p := requestParams(cfg, systemPrompt(cfg), outputSchema(cfg), e)
	b, err := json.Marshal(anthropic.MessageBatchNewParamsRequest{CustomID: e.ID, Params: p})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	_ = json.Unmarshal(b, &got)
	params := got["params"].(map[string]any)
	if params["model"] != "claude-haiku-5-5" {
		t.Errorf("model = %v", params["model"])
	}
	oc := params["output_config"].(map[string]any)
	if oc["effort"] != "low" || oc["format"].(map[string]any)["type"] != "json_schema" {
		t.Errorf("output_config = %v", oc)
	}
	sys := params["system"].([]any)[0].(map[string]any)
	if sys["cache_control"] == nil {
		t.Errorf("system without cache_control")
	}
	if _, ok := params["thinking"]; ok {
		t.Errorf("thinking should not be sent")
	}
	user := params["messages"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(user, e.Body) || !strings.Contains(user, "<subject>Your invoice</subject>") {
		t.Errorf("unexpected prompt: %.200s", user)
	}
}

func msgFromJSON(t *testing.T, s string) anthropic.Message {
	t.Helper()
	var m anthropic.Message
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestParseLabels(t *testing.T) {
	allowed := map[string]bool{"Work": true, "Finance": true}
	m := msgFromJSON(t, `{"id":"m","type":"message","role":"assistant","model":"claude-haiku-5-5","stop_reason":"end_turn",
		"content":[{"type":"thinking","thinking":"","signature":"s"},{"type":"text","text":"{\"labels\":[\"Finance\",\"Finance\",\"Invented\"]}"}],
		"usage":{"input_tokens":10,"output_tokens":5}}`)
	got, err := parseLabels(m, allowed)
	if err != nil || len(got) != 1 || got[0] != "Finance" {
		t.Fatalf("got %v, %v", got, err)
	}

	empty := msgFromJSON(t, `{"stop_reason":"end_turn","content":[{"type":"text","text":"{\"labels\":[]}"}]}`)
	got, err = parseLabels(empty, allowed)
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("got %v, %v", got, err)
	}

	refused := msgFromJSON(t, `{"stop_reason":"refusal","stop_details":{"type":"refusal","category":"cyber"},"content":[]}`)
	if _, err := parseLabels(refused, allowed); err == nil {
		t.Fatal("expected an error on refusal")
	}
}

func TestVersionChangesWithLabels(t *testing.T) {
	a := testConfig()
	b := testConfig()
	b.Labels[0].Description = "other"
	if a.Version() == b.Version() {
		t.Fatal("version should change when a description changes")
	}
}

func TestValidateNestedLabels(t *testing.T) {
	for name, ok := range map[string]bool{
		"Finance/Invoices": true, "A/B/C": true,
		"/Invoices": false, "Finance/": false, "A//B": false, "A/ /B": false,
	} {
		cfg := &Config{Labels: []Label{{Name: name}}}
		cfg.applyDefaults()
		if err := cfg.validate(); (err == nil) != ok {
			t.Errorf("%q: err=%v, expected ok=%v", name, err, ok)
		}
	}
}

func TestStoreRejectsBadIDs(t *testing.T) {
	s, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveEmail(&Email{ID: "../x"}); err == nil {
		t.Fatal("expected an error for an id with path traversal")
	}
	if err := s.SaveEmail(&Email{ID: "abc123"}); err != nil {
		t.Fatal(err)
	}
	if !s.HasEmail("abc123") {
		t.Fatal("email not saved")
	}
}
