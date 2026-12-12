package config

import (
	"strings"
	"testing"
	"time"

	"github.com/knadh/koanf/v2"
)

// validHistorydToken is 40 bytes of visible ASCII.
const validHistorydToken = "historyd-token-0123456789abcdefghijklmno"

// setHistorydEnv sets a valid daemon environment and then the overrides; an
// empty override value unsets the variable for the loader (blank is unset).
func setHistorydEnv(t *testing.T, overrides map[string]string) {
	t.Helper()
	t.Setenv("HISTORYD__LISTEN_ADDR", ":8080")
	t.Setenv("HISTORYD__AUTH_TOKEN", validHistorydToken)
	for k, v := range overrides {
		t.Setenv(k, v)
	}
}

func TestLoadHistorydDefaults(t *testing.T) {
	setHistorydEnv(t, nil)

	cfg, err := LoadHistoryd()
	if err != nil {
		t.Fatalf("LoadHistoryd: %v", err)
	}
	if cfg.Historyd.ListenAddr != ":8080" {
		t.Errorf("ListenAddr = %q, want :8080", cfg.Historyd.ListenAddr)
	}
	if cfg.Historyd.AuthToken != validHistorydToken {
		t.Error("AuthToken was not loaded verbatim")
	}
	if cfg.State.MaxBytes != 512<<20 {
		t.Errorf("State.MaxBytes = %d, want 512 MiB", cfg.State.MaxBytes)
	}
	if cfg.State.HistoryMaxBytes != 384<<20 {
		t.Errorf("State.HistoryMaxBytes = %d, want 384 MiB", cfg.State.HistoryMaxBytes)
	}
	if cfg.Log.Level != "info" {
		t.Errorf("Log.Level = %q, want info", cfg.Log.Level)
	}
}

// TestLoadHistorydSharesTheBotStateDefaults pins the STATE__* defaults the
// daemon does not raise to the bot's values.
func TestLoadHistorydSharesTheBotStateDefaults(t *testing.T) {
	setHistorydEnv(t, nil)

	cfg, err := LoadHistoryd()
	if err != nil {
		t.Fatalf("LoadHistoryd: %v", err)
	}
	bot := koanf.New(".")
	if err := applyDefaults(bot); err != nil {
		t.Fatal(err)
	}
	if got, want := int64(cfg.State.HistoryStreamsMax), bot.Int64("state.history_streams_max"); got != want {
		t.Errorf("HistoryStreamsMax = %d, want the bot default %d", got, want)
	}
	if got, want := cfg.State.ImageCacheMaxBytes, bot.Int64("state.image_cache_max_bytes"); got != want {
		t.Errorf("ImageCacheMaxBytes = %d, want the bot default %d", got, want)
	}
	if got, want := cfg.State.ImageCacheTTL, bot.Duration("state.image_cache_ttl"); got != want {
		t.Errorf("ImageCacheTTL = %s, want the bot default %s", got, want)
	}
	// The bot reads its log level from the runtime settings (#139); only the
	// daemon still reads LOG__LEVEL.
	if cfg.Log.Level != "info" {
		t.Errorf("Log.Level = %q, want info", cfg.Log.Level)
	}
}

func TestLoadHistorydOverrides(t *testing.T) {
	setHistorydEnv(t, map[string]string{
		"HISTORYD__LISTEN_ADDR":        " 10.0.0.5:9000 ",
		"STATE__MAX_BYTES":             "1000000",
		"STATE__HISTORY_MAX_BYTES":     "800000",
		"STATE__HISTORY_STREAMS_MAX":   "77",
		"STATE__IMAGE_CACHE_MAX_BYTES": "4096",
		"STATE__IMAGE_CACHE_TTL":       "90m",
		"LOG__LEVEL":                   "debug",
	})

	cfg, err := LoadHistoryd()
	if err != nil {
		t.Fatalf("LoadHistoryd: %v", err)
	}
	want := StateLimits{
		MaxBytes:           1000000,
		HistoryMaxBytes:    800000,
		HistoryStreamsMax:  77,
		ImageCacheMaxBytes: 4096,
		ImageCacheTTL:      90 * time.Minute,
	}
	if cfg.State != want {
		t.Errorf("State = %+v, want %+v", cfg.State, want)
	}
	if cfg.Historyd.ListenAddr != "10.0.0.5:9000" {
		t.Errorf("ListenAddr = %q, want it trimmed", cfg.Historyd.ListenAddr)
	}
	if cfg.Log.Level != "debug" {
		t.Errorf("Log.Level = %q, want debug", cfg.Log.Level)
	}
}

// TestLoadHistorydIgnoresBackendVariables: the daemon is the remote backend,
// so it reads the STATE__* limits only.
func TestLoadHistorydIgnoresBackendVariables(t *testing.T) {
	setHistorydEnv(t, map[string]string{
		"STATE__BACKEND":         "bogus",
		"STATE__REMOTE__URL":     "x",
		"STATE__REMOTE__TIMEOUT": "not-a-duration",
		"STATE__MAX_BYTES":       "1000000",
	})

	cfg, err := LoadHistoryd()
	if err != nil {
		t.Fatalf("LoadHistoryd: %v", err)
	}
	if cfg.State.MaxBytes != 1000000 {
		t.Errorf("State.MaxBytes = %d, want 1000000", cfg.State.MaxBytes)
	}
}

// TestLoadHistorydIgnoresBotVariables: the daemon reads only HISTORYD__*,
// STATE__* and LOG__*. Each variable here would refuse the bot's boot.
func TestLoadHistorydIgnoresBotVariables(t *testing.T) {
	setHistorydEnv(t, map[string]string{
		"MCP__SERVERS":                  "prod",
		"CONTENT__FETCH__TIMEOUT":       "not-a-duration",
		"CONTENT__EXTRACT__BACKENDS":    "bogus",
		"SYSTEMONE__API_KEY":            "key-without-url",
		"BOT__ADMIN_IDS":                "x,y",
		"LLM__TOOL_LOOP_MAX_ITERATIONS": "many",
		"LOG":                           "debug",
		"STATE":                         "full",
	})

	if _, err := LoadHistoryd(); err != nil {
		t.Fatalf("LoadHistoryd read a bot variable: %v", err)
	}
}

func TestLoadHistorydAcceptsMixedCaseNames(t *testing.T) {
	setHistorydEnv(t, map[string]string{"State__Max_Bytes": "2048"})

	cfg, err := LoadHistoryd()
	if err != nil {
		t.Fatalf("LoadHistoryd: %v", err)
	}
	if cfg.State.MaxBytes != 2048 {
		t.Errorf("State.MaxBytes = %d, want 2048", cfg.State.MaxBytes)
	}
}

func TestLoadHistorydRejects(t *testing.T) {
	for _, tc := range []struct {
		name    string
		env     map[string]string
		wantVar string
	}{
		{"missing listen addr", map[string]string{"HISTORYD__LISTEN_ADDR": ""}, "HISTORYD__LISTEN_ADDR"},
		{"blank listen addr", map[string]string{"HISTORYD__LISTEN_ADDR": "   "}, "HISTORYD__LISTEN_ADDR"},
		{"addr without port", map[string]string{"HISTORYD__LISTEN_ADDR": "localhost"}, "HISTORYD__LISTEN_ADDR"},
		{"addr with empty port", map[string]string{"HISTORYD__LISTEN_ADDR": "localhost:"}, "HISTORYD__LISTEN_ADDR"},
		{"addr with named port", map[string]string{"HISTORYD__LISTEN_ADDR": ":http"}, "HISTORYD__LISTEN_ADDR"},
		{"addr with signed port", map[string]string{"HISTORYD__LISTEN_ADDR": ":+80"}, "HISTORYD__LISTEN_ADDR"},
		{"addr with port 0", map[string]string{"HISTORYD__LISTEN_ADDR": ":0"}, "HISTORYD__LISTEN_ADDR"},
		{"addr with port over range", map[string]string{"HISTORYD__LISTEN_ADDR": ":65536"}, "HISTORYD__LISTEN_ADDR"},
		{"addr with garbage", map[string]string{"HISTORYD__LISTEN_ADDR": "[::1"}, "HISTORYD__LISTEN_ADDR"},
		{"missing token", map[string]string{"HISTORYD__AUTH_TOKEN": ""}, "HISTORYD__AUTH_TOKEN"},
		{"short token", map[string]string{"HISTORYD__AUTH_TOKEN": "short"}, "HISTORYD__AUTH_TOKEN"},
		{"31-byte token", map[string]string{"HISTORYD__AUTH_TOKEN": strings.Repeat("a", 31)}, "HISTORYD__AUTH_TOKEN"},
		{"token with space", map[string]string{"HISTORYD__AUTH_TOKEN": strings.Repeat("a", 20) + " " + strings.Repeat("b", 20)}, "HISTORYD__AUTH_TOKEN"},
		{"token with tab", map[string]string{"HISTORYD__AUTH_TOKEN": strings.Repeat("a", 20) + "\t" + strings.Repeat("b", 20)}, "HISTORYD__AUTH_TOKEN"},
		{"token with surrounding space", map[string]string{"HISTORYD__AUTH_TOKEN": " " + strings.Repeat("a", 40) + " "}, "HISTORYD__AUTH_TOKEN"},
		{"non-ASCII token", map[string]string{"HISTORYD__AUTH_TOKEN": strings.Repeat("a", 32) + "é"}, "HISTORYD__AUTH_TOKEN"},
		{"token with DEL", map[string]string{"HISTORYD__AUTH_TOKEN": strings.Repeat("a", 32) + "\x7f"}, "HISTORYD__AUTH_TOKEN"},
		{"zero max bytes", map[string]string{"STATE__MAX_BYTES": "0"}, "STATE__MAX_BYTES"},
		{"negative max bytes", map[string]string{"STATE__MAX_BYTES": "-1"}, "STATE__MAX_BYTES"},
		{"zero history max bytes", map[string]string{"STATE__HISTORY_MAX_BYTES": "0"}, "STATE__HISTORY_MAX_BYTES"},
		{"negative history max bytes", map[string]string{"STATE__HISTORY_MAX_BYTES": "-5"}, "STATE__HISTORY_MAX_BYTES"},
		{"zero streams", map[string]string{"STATE__HISTORY_STREAMS_MAX": "0"}, "STATE__HISTORY_STREAMS_MAX"},
		{"negative streams", map[string]string{"STATE__HISTORY_STREAMS_MAX": "-3"}, "STATE__HISTORY_STREAMS_MAX"},
		{"zero image cache", map[string]string{"STATE__IMAGE_CACHE_MAX_BYTES": "0"}, "STATE__IMAGE_CACHE_MAX_BYTES"},
		{"negative image cache", map[string]string{"STATE__IMAGE_CACHE_MAX_BYTES": "-1"}, "STATE__IMAGE_CACHE_MAX_BYTES"},
		{"zero image ttl", map[string]string{"STATE__IMAGE_CACHE_TTL": "0s"}, "STATE__IMAGE_CACHE_TTL"},
		{"negative image ttl", map[string]string{"STATE__IMAGE_CACHE_TTL": "-1h"}, "STATE__IMAGE_CACHE_TTL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setHistorydEnv(t, tc.env)

			cfg, err := LoadHistoryd()
			if err == nil {
				t.Fatalf("LoadHistoryd succeeded: %+v", cfg.State)
			}
			if !strings.Contains(err.Error(), tc.wantVar) {
				t.Errorf("error %q does not name %s", err, tc.wantVar)
			}
			if token := tc.env["HISTORYD__AUTH_TOKEN"]; strings.TrimSpace(token) != "" && strings.Contains(err.Error(), strings.TrimSpace(token)) {
				t.Errorf("error %q echoes the token", err)
			}
			if strings.Contains(err.Error(), validHistorydToken) {
				t.Errorf("error %q echoes the token", err)
			}
		})
	}
}

func TestLoadHistorydAcceptsBoundaryValues(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
	}{
		{"exactly 32-byte token", map[string]string{"HISTORYD__AUTH_TOKEN": strings.Repeat("Z", 32)}},
		{"token of every visible ASCII byte", map[string]string{"HISTORYD__AUTH_TOKEN": visibleASCII()}},
		{"port 1", map[string]string{"HISTORYD__LISTEN_ADDR": ":1"}},
		{"port 65535", map[string]string{"HISTORYD__LISTEN_ADDR": "127.0.0.1:65535"}},
		{"IPv6 host", map[string]string{"HISTORYD__LISTEN_ADDR": "[::1]:8080"}},
		{"named host", map[string]string{"HISTORYD__LISTEN_ADDR": "historyd:8080"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setHistorydEnv(t, tc.env)

			if _, err := LoadHistoryd(); err != nil {
				t.Fatalf("LoadHistoryd: %v", err)
			}
		})
	}
}

// TestLoadHistorydParseErrorsDoNotEchoTheToken: a token mispasted into a
// numeric variable must not reach the error text.
func TestLoadHistorydParseErrorsDoNotEchoTheToken(t *testing.T) {
	setHistorydEnv(t, map[string]string{"STATE__MAX_BYTES": validHistorydToken})

	_, err := LoadHistoryd()
	if err == nil {
		t.Fatal("LoadHistoryd succeeded")
	}
	if strings.Contains(err.Error(), validHistorydToken) {
		t.Errorf("error %q echoes the token", err)
	}
}

func TestValidateAuthToken(t *testing.T) {
	for _, tc := range []struct {
		name  string
		token string
		ok    bool
	}{
		{"empty", "", false},
		{"31 bytes", strings.Repeat("x", MinTokenLength-1), false},
		{"exactly 32", strings.Repeat("x", MinTokenLength), true},
		{"space inside", strings.Repeat("x", 16) + " " + strings.Repeat("x", 16), false},
		{"non-ASCII", strings.Repeat("x", 31) + "ж", false},
		{"control byte", strings.Repeat("x", 32) + "\n", false},
		{"visible ASCII", visibleASCII(), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateAuthToken(tc.token)
			if (err == nil) != tc.ok {
				t.Fatalf("ValidateAuthToken = %v, want ok=%v", err, tc.ok)
			}
			if err != nil && tc.token != "" && strings.Contains(err.Error(), tc.token) {
				t.Errorf("error %q echoes the token", err)
			}
		})
	}
}

func visibleASCII() string {
	var b strings.Builder
	for c := byte(0x21); c <= 0x7e; c++ {
		b.WriteByte(c)
	}

	return b.String()
}
