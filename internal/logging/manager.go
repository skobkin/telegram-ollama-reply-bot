package logging

import (
	"log/slog"
	"sync"

	"telegram-ollama-reply-bot/internal/support/secretscrub"
)

// Manager owns process logger configuration and scoped child logger creation.
// Every logger it hands out shares one level, so SetLevel applies to loggers
// created before the change too.
type Manager struct {
	mu       sync.RWMutex
	logger   *slog.Logger
	scrubber *secretscrub.Scrubber
	level    *slog.LevelVar
}

// NewManager creates a manager with sane defaults.
func NewManager(opts Options) (*Manager, error) {
	m := &Manager{scrubber: opts.Scrubber, level: new(slog.LevelVar)}
	if err := m.Configure(opts); err != nil {
		return nil, err
	}

	return m, nil
}

// Configure applies runtime logger settings.
func (m *Manager) Configure(opts Options) error {
	level, err := parseLevel(opts.Level)
	if err != nil {
		return err
	}
	logger := buildLogger(opts, m.level, m.scrubber)

	m.mu.Lock()
	defer m.mu.Unlock()

	m.level.Set(level.Level())
	m.logger = logger
	if opts.SetDefault {
		slog.SetDefault(logger)
	}

	return nil
}

// SetLevel changes the level of every logger the manager handed out. An
// unknown level is refused and the current one stays.
func (m *Manager) SetLevel(raw string) error {
	level, err := parseLevel(raw)
	if err != nil {
		return err
	}
	m.level.Set(level.Level())

	return nil
}

// Logger returns a component-scoped logger with package attribute set.
func (m *Manager) Logger(pkg string) *slog.Logger {
	m.mu.RLock()
	defer m.mu.RUnlock()

	return m.logger.With("pkg", pkg)
}
