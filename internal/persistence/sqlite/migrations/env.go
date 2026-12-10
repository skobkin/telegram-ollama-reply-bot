package migrations

import "strings"

// Env is a snapshot of the process environment for migrations that move
// retired environment settings into the database. Names are upper-cased and
// blank values are dropped, matching how the configuration loader treats
// them (it lowercases every name and ignores blank values).
type Env map[string]string

// EnvFromEnviron builds an Env from os.Environ-style "NAME=value" entries.
// For a name given more than once, the last non-blank value wins.
func EnvFromEnviron(environ []string) Env {
	env := Env{}
	for _, entry := range environ {
		name, value, found := strings.Cut(entry, "=")
		if !found || name == "" || strings.TrimSpace(value) == "" {
			continue
		}
		env[strings.ToUpper(name)] = value
	}

	return env
}

// Lookup returns the value of a variable, matching its name case-insensitively.
func (e Env) Lookup(name string) (string, bool) {
	value, ok := e[strings.ToUpper(name)]

	return value, ok
}

// Option configures Apply.
type Option func(*options)

type options struct {
	env Env
}

// WithEnv hands the environment snapshot to the migrations that read retired
// settings. Without it they see an empty environment and use their defaults.
func WithEnv(env Env) Option {
	return func(o *options) { o.env = env }
}
