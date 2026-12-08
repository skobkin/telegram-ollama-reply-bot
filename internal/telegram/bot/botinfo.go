package bot

import t "github.com/mymmrac/telego"

type botInfo struct {
	ID                      int64
	Username                string
	FirstName               string
	IsBot                   bool
	CanJoinGroups           bool
	CanReadAllGroupMessages bool
	SupportsInlineQueries   bool
}

func botInfoFromUser(user *t.BotFullInfo) botInfo {
	if user == nil {
		return botInfo{}
	}

	return botInfo{
		ID:                      user.ID,
		Username:                user.Username,
		FirstName:               user.FirstName,
		IsBot:                   user.IsBot,
		CanJoinGroups:           user.CanJoinGroups,
		CanReadAllGroupMessages: user.CanReadAllGroupMessages,
		SupportsInlineQueries:   user.SupportsInlineQueries,
	}
}
