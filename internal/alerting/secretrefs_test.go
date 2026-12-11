package alerting

import (
	"strings"
	"testing"

	"github.com/prometheus/alertmanager/config"

	"github.com/ijcodelabs/vigil/internal/secrets"
)

const refConfig = `# contacts
global:
  slack_api_url_secret: alerts/slack#url
route:
  receiver: ops
  routes:
    - receiver: hooks
receivers:
  - name: ops
    telegram_configs:
      - chat_id: -100123
        bot_token_secret: alerts/telegram#bot_token # from the store
        api_url: https://api.telegram.example.com
    slack_configs:
      - channel: '#ops'
  - name: hooks
    webhook_configs:
      - url: 'https://hooks.example.com/in?a=1,2' # written in
        http_config:
          basic_auth: {username: vigil, password: "pa\"ss"}
      - url_secret: alerts/hook#url
    email_configs:
      - to: ops@example.com
        from: vigil@example.com
        smarthost: mail.example.com:587
        auth_username: vigil
        auth_password: plain-text-here
`

func TestSecretFieldsAreFoundByAlertmanagersTypes(t *testing.T) {
	fields, err := SecretFields(refConfig)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]SecretField{}
	for _, f := range fields {
		got[f.Location] = f
	}
	want := map[string]string{ // location → ref, or "" when written in
		"global/slack_api_url":                                          "alerts/slack#url",
		"receivers/0/telegram_configs/0/bot_token":                      "alerts/telegram#bot_token",
		"receivers/1/webhook_configs/0/url":                             "",
		"receivers/1/webhook_configs/0/http_config/basic_auth/password": "",
		"receivers/1/webhook_configs/1/url":                             "alerts/hook#url",
		"receivers/1/email_configs/0/auth_password":                     "",
	}
	if len(got) != len(want) {
		t.Errorf("found %d fields, want %d: %+v", len(got), len(want), fields)
	}
	for loc, ref := range want {
		f, ok := got[loc]
		switch {
		case !ok:
			t.Errorf("%s not found", loc)
		case ref == "" && f.Ref != nil, ref != "" && (f.Ref == nil || RefString(*f.Ref) != ref):
			t.Errorf("%s: ref %v, want %q", loc, f.Ref, ref)
		}
	}
	if f := got["receivers/0/telegram_configs/0/bot_token"]; f.Receiver != "ops" || f.Integration != "telegram" || f.Index != 0 || f.Field != "bot_token" {
		t.Errorf("telegram field: %+v", f)
	}
	if f := got["receivers/1/webhook_configs/0/http_config/basic_auth/password"]; f.Receiver != "hooks" || f.Integration != "webhook" || f.Field != "http_config/basic_auth/password" {
		t.Errorf("basic auth field: %+v", f)
	}
	if f := got["global/slack_api_url"]; f.Integration != "global" || f.Receiver != "" {
		t.Errorf("global field: %+v", f)
	}
}

func TestResolvePutsValuesInAndLeavesOutWhatIsMissing(t *testing.T) {
	values := map[secrets.Ref]string{
		{Path: "alerts/slack", Field: "url"}:          "https://slack.example.com/services/T0/B0/x",
		{Path: "alerts/telegram", Field: "bot_token"}: "123456:bot-token-for-tests",
		{Path: "alerts/hook", Field: "url"}:           "https://hook.example.com/with \"quotes\"",
	}
	lookup := func(r secrets.Ref) (string, bool) { v, ok := values[r]; return v, ok }
	out, missing, err := Resolve(refConfig, lookup)
	if err != nil || len(missing) != 0 {
		t.Fatalf("resolve: %v, missing %v", err, missing)
	}
	conf, err := config.Load(out)
	if err != nil {
		t.Fatalf("the resolved text does not load: %v\n%s", err, out)
	}
	if got := string(conf.Receivers[0].TelegramConfigs[0].BotToken); got != "123456:bot-token-for-tests" {
		t.Errorf("bot token %q", got)
	}
	if conf.Global.SlackAPIURL == nil || conf.Global.SlackAPIURL.String() != "https://slack.example.com/services/T0/B0/x" {
		t.Errorf("global slack url %v", conf.Global.SlackAPIURL)
	}
	// What Alertmanager shows of its configuration masks the values.
	if s := conf.String(); strings.Contains(s, "bot-token-for-tests") || strings.Contains(s, "slack.example.com") || !strings.Contains(s, "<secret>") {
		t.Errorf("the configuration shows a value:\n%s", s)
	}

	// The telegram token is missing: that integration is left out, the rest stays.
	delete(values, secrets.Ref{Path: "alerts/telegram", Field: "bot_token"})
	out, missing, err = Resolve(refConfig, lookup)
	if err != nil || len(missing) != 1 || missing[0].Integration != "telegram" {
		t.Fatalf("resolve with one missing: %v, %+v", err, missing)
	}
	conf, err = config.Load(out)
	if err != nil {
		t.Fatalf("does not load: %v\n%s", err, out)
	}
	if len(conf.Receivers[0].TelegramConfigs) != 0 || len(conf.Receivers[0].SlackConfigs) != 1 || len(conf.Receivers[1].WebhookConfigs) != 2 {
		t.Errorf("left out the wrong things:\n%s", out)
	}

	// A text that names no secret comes back as it is.
	plain := "route:\n  receiver: none\nreceivers:\n  - name: none # a comment\n"
	if out, _, err := Resolve(plain, lookup); err != nil || out != plain {
		t.Errorf("plain text changed: %q %v", out, err)
	}
}

func TestReferencesThatCannotWork(t *testing.T) {
	for name, text := range map[string]string{
		"both":      "receivers:\n  - name: a\n    telegram_configs:\n      - bot_token: x\n        bot_token_secret: a#b\n        chat_id: 1\n",
		"with file": "receivers:\n  - name: a\n    telegram_configs:\n      - bot_token_file: /x\n        bot_token_secret: a#b\n        chat_id: 1\n",
		"no field":  "receivers:\n  - name: a\n    telegram_configs:\n      - bot_token_secret: alerts/telegram\n        chat_id: 1\n",
		"bad path":  "receivers:\n  - name: a\n    telegram_configs:\n      - bot_token_secret: ../x#y\n        chat_id: 1\n",
	} {
		if _, err := SecretFields(text); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A key that is not secret where it stands is not a reference: a
	// Telegram api_url is a plain URL, and api_url_secret is unknown there.
	if fields, err := SecretFields("receivers:\n  - name: a\n    telegram_configs:\n      - api_url: https://t.example.com\n        chat_id: 1\n        bot_token: x\n"); err != nil || len(fields) != 1 || fields[0].Field != "bot_token" {
		t.Errorf("telegram api_url taken for a secret: %+v %v", fields, err)
	}
	// oauth2's client_secret is a secret of its own, not a reference to "client".
	text := "receivers:\n  - name: a\n    webhook_configs:\n      - url: https://h.example.com\n        http_config:\n          oauth2: {client_id: c, client_secret: s, token_url: 'https://t.example.com'}\n"
	if fields, err := SecretFields(text); err != nil || len(fields) != 2 || fields[1].Field != "http_config/oauth2/client_secret" || fields[1].Ref != nil {
		t.Errorf("client_secret: %+v %v", fields, err)
	}
}

func TestSetSecretRefEditsOneLine(t *testing.T) {
	ref := secrets.Ref{Path: "alerts/hooks", Field: "webhook_url"}
	out, err := SetSecretRef(refConfig, "receivers/1/webhook_configs/0/url", ref)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "      - url_secret: alerts/hooks#webhook_url # written in\n") {
		t.Errorf("edited line:\n%s", out)
	}
	if strings.Count(out, "\n") != strings.Count(refConfig, "\n") || !strings.HasPrefix(out, "# contacts\n") {
		t.Errorf("more than one line changed:\n%s", out)
	}
	// A value in a flow mapping, with a quote inside.
	out, err = SetSecretRef(out, "receivers/1/webhook_configs/0/http_config/basic_auth/password", secrets.Ref{Path: "alerts/hooks", Field: "pass word"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `basic_auth: {username: vigil, password_secret: "alerts/hooks#pass word"}`) {
		t.Errorf("flow edit:\n%s", out)
	}
	// An existing reference is pointed elsewhere.
	out, err = SetSecretRef(out, "receivers/0/telegram_configs/0/bot_token", secrets.Ref{Path: "alerts/tg2", Field: "token"})
	if err != nil || !strings.Contains(out, "bot_token_secret: alerts/tg2#token # from the store\n") {
		t.Errorf("re-pointed: %v\n%s", err, out)
	}
	if _, err := SecretFields(out); err != nil {
		t.Errorf("the result does not read: %v", err)
	}
	if _, err := SetSecretRef(refConfig, "receivers/9/x", ref); err != ErrNoSuchField {
		t.Errorf("unknown location: %v", err)
	}
	block := "receivers:\n  - name: a\n    email_configs:\n      - to: x@example.com\n        auth_password: |\n          multi\n"
	if _, err := SetSecretRef(block, "receivers/0/email_configs/0/auth_password", ref); err == nil {
		t.Error("a block scalar was edited")
	}
}
