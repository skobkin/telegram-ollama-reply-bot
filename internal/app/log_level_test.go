package app

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/logging"
)

// The stored level applies at boot, and every later change of log_level
// applies at once and is logged with the admin who made it; other settings
// leave the level alone.
func TestLogLevelFollowsTheSettings(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	manager, err := logging.NewManager(logging.Options{Writer: &buf, Level: "info"})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	logger := manager.Logger("app")

	runtime := adminconfig.DefaultRuntimeSettings()
	runtime.LogLevel = adminconfig.LogLevelDebug
	admin := adminconfig.NewService(&settingsStubStore{global: adminconfig.GlobalSettings{Runtime: &runtime}}, nil, nil)

	hook := followLogLevel(context.Background(), admin, manager, logger)
	logger.Debug("boot debug")
	if !strings.Contains(buf.String(), `"msg":"boot debug"`) {
		t.Fatalf("the stored level must apply at boot: %q", buf.String())
	}

	hook(context.Background(), "chat_model", "", 7)
	hook(context.Background(), "log_level", adminconfig.LogLevelWarn, 42)
	if !strings.Contains(buf.String(), `"msg":"log level changed"`) || !strings.Contains(buf.String(), `"actor_id":42`) {
		t.Fatalf("a level change must be logged with the admin: %q", buf.String())
	}
	buf.Reset()
	logger.Info("now hidden")
	if buf.Len() != 0 {
		t.Fatalf("the changed level must apply at once: %q", buf.String())
	}
}

// A failed settings read keeps the boot level and says so.
func TestLogLevelKeepsTheBootLevelWithoutSettings(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	manager, err := logging.NewManager(logging.Options{Writer: &buf, Level: "info"})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(&buf, nil))

	followLogLevel(context.Background(), adminconfig.NewService(failingSettingsStore{}, nil, nil), manager, logger)
	if !strings.Contains(buf.String(), "level=WARN") {
		t.Fatalf("a failed read must warn: %q", buf.String())
	}
	buf.Reset()
	manager.Logger("x").Debug("hidden")
	if buf.Len() != 0 {
		t.Fatalf("the boot level must stay: %q", buf.String())
	}
}

// failingSettingsStore fails every settings read.
type failingSettingsStore struct {
	adminconfig.Store
}

func (failingSettingsStore) GetGlobalSettings(context.Context) (adminconfig.GlobalSettings, error) {
	return adminconfig.GlobalSettings{}, context.DeadlineExceeded
}
