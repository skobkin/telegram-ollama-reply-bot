package bot

import (
	"testing"

	tg "github.com/mymmrac/telego"
	tu "github.com/mymmrac/telego/telegoutil"
)

// A message with an ID is answered; a message without one (the turn of a
// scheduled task has no trigger) is not: Telegram rejects reply parameters for
// message 0.
func TestReplyParametersAreSetOnlyForARealMessage(t *testing.T) {
	b := &Bot{}

	answered := b.reply(tg.Message{MessageID: 12}, tu.Message(tu.ID(1), "hi"))
	if answered.ReplyParameters == nil || answered.ReplyParameters.MessageID != 12 {
		t.Fatalf("a reply must answer its message: %+v", answered.ReplyParameters)
	}

	unanswered := b.reply(tg.Message{}, tu.Message(tu.ID(1), "hi"))
	if unanswered.ReplyParameters != nil {
		t.Fatalf("a message without an ID has nothing to answer: %+v", unanswered.ReplyParameters)
	}
}

func TestRichMessageParamsReplyParametersAreSetOnlyForARealMessage(t *testing.T) {
	answered := buildRichMessageParams(tu.ID(-100), tg.Message{MessageID: 12, MessageThreadID: 5}, "text")
	if answered.ReplyParameters == nil || answered.ReplyParameters.MessageID != 12 || answered.MessageThreadID != 5 {
		t.Fatalf("params = %+v", answered)
	}

	unanswered := buildRichMessageParams(tu.ID(-100), tg.Message{MessageThreadID: 5}, "text")
	if unanswered.ReplyParameters != nil {
		t.Fatalf("a message without an ID has nothing to answer: %+v", unanswered.ReplyParameters)
	}
	if unanswered.MessageThreadID != 5 {
		t.Fatalf("the topic must be kept: %+v", unanswered)
	}
}
