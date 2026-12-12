// Package adminalert sends emergency direct messages to the bot
// administrators and keeps working when only the Telegram connection is
// available.
//
// Boundary rule: the package must not import, directly or transitively,
// adminconfig, persistence, llm, tooluse, execution, state, historyd, the
// secretscrub package or Sentry. Sentry reporting, menu handling and secret
// scrubbing reach it as plain injected functions. A test enforces the rule.
//
// Content is constants plus typed fields: titles and hints are fixed strings
// declared by the alert source, and the only dynamic value is a time. Error
// text, chat content and prompts never enter a message.
//
// Delivery is at least once: a send that timed out may still have arrived,
// and the retry can then duplicate it.
package adminalert
