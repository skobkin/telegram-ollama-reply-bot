package bot

import (
	"context"
	"errors"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/support/safeerr"

	t "github.com/mymmrac/telego"
	ta "github.com/mymmrac/telego/telegoapi"
)

// Telegram's privacy mode keeps a bot from receiving ordinary group messages
// unless it administers the group, so proactive participation silently sees
// next to nothing there.

// enforceBotSettings turns privacy mode off when the deployment asked for it,
// updating the identity on success. A refusal is not fatal: the bot works as
// before.
func (b *Bot) enforceBotSettings(ctx context.Context) {
	if !b.cfg.Telegram.ReadAllGroupMessages || b.identity().CanReadAllGroupMessages {
		return
	}

	logger := b.loggerFromContext(ctx)
	enabled := true
	callCtx, cancel := context.WithTimeout(ctx, startupCallTimeout)
	defer cancel()
	// Only this setting: unset fields keep their @BotFather values.
	err := b.api.SetMySettings(callCtx, &t.SetMySettingsParams{CanReadAllGroupMessages: &enabled})
	if err != nil {
		// The request URL embeds the bot token, so only Telegram's numeric
		// code is kept from the cause.
		attrs := []any{"error", safeerr.WrapTransport(errBotSettings, err)}
		var apiErr *ta.Error
		if errors.As(err, &apiErr) && apiErr != nil {
			attrs = append(attrs, "error_code", apiErr.ErrorCode)
		}
		logger.Warn("cannot disable telegram privacy mode", attrs...)

		return
	}
	b.meMu.Lock()
	b.me.CanReadAllGroupMessages = true
	b.meMu.Unlock()
	logger.Info("telegram privacy mode disabled", "hint", "groups the bot joined earlier may need it removed and added again")
}

// PrivacyModeBlocksParticipation reports whether privacy mode is on although
// proactive participation is configured for some group.
func (b *Bot) PrivacyModeBlocksParticipation(ctx context.Context) bool {
	me := b.identity()
	if me.ID == 0 || me.CanReadAllGroupMessages || b.admin == nil {
		return false
	}

	configured, err := b.admin.AnyGroupConfig(ctx, func(resolved adminconfig.ResolvedChatConfig) bool {
		return resolved.InteractionProfile != adminconfig.ProfileNonInteractive && b.participationEnabled(resolved)
	})
	if err != nil {
		b.loggerFromContext(ctx).Warn("cannot check whether privacy mode blocks participation", "error", err)

		return false
	}

	return configured
}

func (b *Bot) warnAboutPrivacyMode(ctx context.Context) {
	if !b.PrivacyModeBlocksParticipation(ctx) {
		return
	}
	b.loggerFromContext(ctx).Warn("telegram privacy mode is on while proactive participation is configured",
		"hint", "disable it in @BotFather or set BOT__TELEGRAM__READ_ALL_GROUP_MESSAGES=true; groups where the bot is an admin are unaffected")
}
