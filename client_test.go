package signalplait_test

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	signalplait "github.com/signal-plait/sp-golang-sdk"
)

func TestNew_RefusesClearTextBases(t *testing.T) {
	base := signalplait.Config{ClientID: "spc_x", ClientSecret: "sp_secret_x"}

	cases := []struct {
		name    string
		mutate  func(c *signalplait.Config)
		wantErr string
	}{
		{"clear-text APIBase", func(c *signalplait.Config) { c.APIBase = "http://api.example.com/v1" }, "APIBase"},
		{"clear-text AuthBase", func(c *signalplait.Config) { c.AuthBase = "http://auth.example.com" }, "AuthBase"},
		{"APIBase with no scheme", func(c *signalplait.Config) { c.APIBase = "api.example.com/v1" }, "APIBase"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := base
			c.mutate(&cfg)
			_, err := signalplait.New(cfg)
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("err = %v, want a refusal naming %s", err, c.wantErr)
			}
		})
	}
}

func TestNew_AcceptsHTTPSAndLoopbackBases(t *testing.T) {
	for _, cfg := range []signalplait.Config{
		{ClientID: "a", ClientSecret: "b"},
		{ClientID: "a", ClientSecret: "b", AuthBase: "https://auth.example.com/auth", APIBase: "https://api.example.com/customer/v1"},
		{ClientID: "a", ClientSecret: "b", AuthBase: "http://127.0.0.1:8080/auth", APIBase: "http://localhost:8081/customer/v1"},
	} {
		c, err := signalplait.New(cfg)
		if err != nil {
			t.Errorf("New(%+v) = %v", cfg, err)
			continue
		}
		_ = c.Close()
	}
}

func TestDefaultBasesAreHTTPS(t *testing.T) {
	for _, u := range []string{signalplait.DefaultAuthBase, signalplait.DefaultAPIBase} {
		if !strings.HasPrefix(u, "https://") {
			t.Errorf("default base %s is not https", u)
		}
	}
}

func TestConfig_PrintsWithoutItsSecret(t *testing.T) {
	cfg := signalplait.Config{ClientID: "spc_x", ClientSecret: "sp_secret_VERYSECRET"}
	for _, got := range []string{fmt.Sprintf("%v", cfg), fmt.Sprintf("%+v", cfg), fmt.Sprintf("%#v", cfg)} {
		if strings.Contains(got, "VERYSECRET") || !strings.Contains(got, "spc_x") {
			t.Errorf("Config printed as %s", got)
		}
	}
}

func TestClient_PrintsWithoutTheSecret(t *testing.T) {
	c, err := signalplait.New(signalplait.Config{ClientID: "spc_x", ClientSecret: "sp_secret_SUPERSECRET"})
	if err != nil {
		t.Fatal(err)
	}
	holder := struct{ C *signalplait.Client }{c}
	var logs strings.Builder
	slog.New(slog.NewTextHandler(&logs, nil)).Info("x", "client", c, "conn", c.Connection, "holder", holder)
	for _, got := range []string{
		fmt.Sprintf("%v", c), fmt.Sprintf("%+v", c), fmt.Sprintf("%#v", c),
		fmt.Sprintf("%v", c.Connection), fmt.Sprintf("%+v", c.Connection), fmt.Sprintf("%#v", c.Connection),
		fmt.Sprintf("%+v", holder), fmt.Sprintf("%#v", holder), logs.String(),
	} {
		if strings.Contains(got, "SUPERSECRET") {
			t.Errorf("a printed Client leaks the secret: %s", got)
		}
	}
}

func TestConfig_IsRedactedInJSONAndSlog(t *testing.T) {
	cfg := signalplait.Config{ClientID: "spc_x", ClientSecret: "sp_secret_SUPERSECRET"}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var logs strings.Builder
	slog.New(slog.NewJSONHandler(&logs, nil)).Info("x", "cfg", cfg)
	slog.New(slog.NewTextHandler(&logs, nil)).Info("x", "cfg", cfg)
	for _, got := range []string{string(raw), logs.String()} {
		if strings.Contains(got, "SUPERSECRET") {
			t.Errorf("leaks: %s", got)
		}
	}
}
