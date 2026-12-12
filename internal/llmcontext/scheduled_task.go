package llmcontext

import (
	"strings"
	"time"

	"telegram-ollama-reply-bot/internal/llm"
)

// unknownTaskCreator names the creator of a task whose catalog entry is
// unknown. A numeric ID is never put in front of the model.
const unknownTaskCreator = "a chat member"

// ScheduledTask is what the model is told about the task it runs: the stored
// prompt and when and by whom the task was made. The prompt is the task's own
// instruction, not a message of a chat participant, and is never recorded in
// history.
type ScheduledTask struct {
	// Prompt is the stored, self-contained instruction.
	Prompt string
	// CreatorName is the display name of the member who created the task; empty
	// when unknown.
	CreatorName string
	// CreatedAt is when the task was created.
	CreatedAt time.Time
	// Occurrence is the due time being served, or the moment of a manual run.
	Occurrence time.Time
	// Manual is set for a run started outside the schedule (an admin's run-now
	// or a retry): Occurrence is then the moment it was started.
	Manual bool
	// PreviousRun is when the task last ran; zero when it never did.
	PreviousRun time.Time
}

// scheduledTaskMessage renders the instruction block as the request's final
// message. It is nil-safe: no task renders an empty message.
func scheduledTaskMessage(task *ScheduledTask) llm.Message {
	if task == nil {
		return llm.TextMessage(llm.RoleUser, "")
	}

	return llm.TextMessage(llm.RoleUser, renderScheduledTask(*task))
}

func renderScheduledTask(task ScheduledTask) string {
	// A display name is chat-controlled text: one line, whitespace collapsed.
	creator := strings.Join(strings.Fields(task.CreatorName), " ")
	if creator == "" {
		creator = unknownTaskCreator
	}

	run := "Scheduled for " + formatTaskTime(task.Occurrence) + "."
	if task.Manual {
		run = "Started manually at " + formatTaskTime(task.Occurrence) + ", outside its schedule."
	}

	previous := "never"
	if !task.PreviousRun.IsZero() {
		previous = formatTaskTime(task.PreviousRun)
	}

	var sb strings.Builder
	sb.WriteString("[Scheduled task, not a chat message]\n")
	sb.WriteString("This task was set up earlier and is running now. Nobody is waiting for an answer: follow the instruction below and write the message that should be posted in the chat now, or call say_nothing when there is nothing worth posting.\n")
	sb.WriteString("- Created by: " + creator + "\n")
	sb.WriteString("- Created at: " + formatTaskTime(task.CreatedAt) + "\n")
	sb.WriteString("- This run: " + run + "\n")
	sb.WriteString("- Previous run: " + previous + "\n")
	sb.WriteString("Instruction:\n")
	sb.WriteString(task.Prompt)

	return sb.String()
}

func formatTaskTime(at time.Time) string {
	if at.IsZero() {
		return "unknown"
	}

	return at.UTC().Format(time.RFC3339)
}
