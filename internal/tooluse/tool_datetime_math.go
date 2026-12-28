package tooluse

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"time"
)

type datetimeMathInput struct {
	Operation      string `json:"operation"`
	Timestamp      string `json:"timestamp"`
	Left           string `json:"left"`
	Right          string `json:"right"`
	TargetTimezone string `json:"target_timezone"`
	Years          *int   `json:"years"`
	Months         *int   `json:"months"`
	Days           *int   `json:"days"`
	Hours          *int   `json:"hours"`
	Minutes        *int   `json:"minutes"`
	Seconds        *int   `json:"seconds"`
}

func datetimeMathHandler(_ context.Context, callCtx CallContext, args json.RawMessage) (toolResult, error) {
	var input datetimeMathInput
	if !decodeToolJSON(args, &input) {
		// The schema sent to the model is open (see modelToolSchema), so an
		// invented name reaches this point and needs the valid ones spelled out.
		result := datetimeErrorResult("invalid_arguments",
			"send an object with only operation, timestamp, left, right, target_timezone, "+
				"years, months, days, hours, minutes, seconds; shift amounts are whole numbers")
		logToolResult(callCtx, result)

		return result, nil
	}

	if invalid := input.checkRequiredFields(); invalid != nil {
		logToolResult(callCtx, *invalid)

		return *invalid, nil
	}

	var result toolResult
	switch input.Operation {
	case "diff":
		result = datetimeMathDiff(input)
	case "shift":
		result = datetimeMathShift(input)
	case "weekday":
		result = datetimeMathWeekday(input)
	case "convert_timezone":
		result = datetimeMathConvertTimezone(input)
	case "":
		result = datetimeErrorResult("missing_required_field",
			"set operation: diff(left,right), shift(timestamp + years/months/days/hours/minutes/seconds), "+
				"weekday(timestamp), convert_timezone(timestamp,target_timezone)")
	default:
		result = datetimeErrorResult("invalid_operation", "operation must be one of diff, shift, weekday, convert_timezone")
	}

	logToolResult(callCtx, result, "data", result.Data)

	return result, nil
}

// checkRequiredFields reports everything the operation needs and all that is
// missing at once, to save retries. Presence is checked before formats, so a
// present but malformed timestamp is reported only after the missing fields are
// filled in. The messages must stay within the 160 characters a model-facing
// error keeps.
func (input datetimeMathInput) checkRequiredFields() *toolResult {
	var requirement string
	var missing []string
	require := func(name, value string) {
		if value == "" {
			missing = append(missing, name)
		}
	}

	switch input.Operation {
	case "diff":
		requirement = "diff needs left and right"
		require("left", input.Left)
		require("right", input.Right)
	case "shift":
		requirement = "shift needs timestamp and at least one of years, months, days, hours, minutes, seconds"
		require("timestamp", input.Timestamp)
	case "weekday":
		requirement = "weekday needs timestamp"
		require("timestamp", input.Timestamp)
	case "convert_timezone":
		requirement = "convert_timezone needs timestamp and target_timezone"
		require("timestamp", input.Timestamp)
		require("target_timezone", input.TargetTimezone)
	}

	code := "missing_required_field"
	if input.Operation == "shift" && !input.hasShiftFields() {
		if len(missing) == 0 {
			code = "empty_shift"
		}
		missing = append(missing, "a shift amount such as hours")
	}
	if len(missing) == 0 {
		return nil
	}

	result := datetimeErrorResult(code, requirement+"; missing: "+strings.Join(missing, ", "))

	return &result
}

func datetimeMathDiff(input datetimeMathInput) toolResult {
	left, invalid := parseRequiredRFC3339(input.Left, "left")
	if invalid != nil {
		return *invalid
	}

	right, invalid := parseRequiredRFC3339(input.Right, "right")
	if invalid != nil {
		return *invalid
	}

	duration := right.Sub(left)
	durationSeconds := duration.Seconds()

	sign := 0
	switch {
	case durationSeconds > 0:
		sign = 1
	case durationSeconds < 0:
		sign = -1
	}

	return toolResult{
		Status:  "ok",
		Summary: "Datetime diff computed",
		Data: map[string]any{
			"operation":        "diff",
			"left":             left.Format(time.RFC3339),
			"right":            right.Format(time.RFC3339),
			"duration_seconds": int64(math.Round(durationSeconds)),
			"duration_minutes": durationSeconds / 60,
			"duration_hours":   durationSeconds / 3600,
			"duration_days":    durationSeconds / 86400,
			"sign":             sign,
		},
	}
}

func datetimeMathShift(input datetimeMathInput) toolResult {
	sourceTime, invalid := parseRequiredRFC3339(input.Timestamp, "timestamp")
	if invalid != nil {
		return *invalid
	}

	shifted := sourceTime.AddDate(input.shiftValue(input.Years), input.shiftValue(input.Months), input.shiftValue(input.Days))
	duration := time.Duration(input.shiftValue(input.Hours))*time.Hour +
		time.Duration(input.shiftValue(input.Minutes))*time.Minute +
		time.Duration(input.shiftValue(input.Seconds))*time.Second
	shifted = shifted.Add(duration)

	return toolResult{
		Status:  "ok",
		Summary: "Datetime shifted",
		Data: map[string]any{
			"operation": "shift",
			"input":     sourceTime.Format(time.RFC3339),
			"result":    shifted.Format(time.RFC3339),
		},
	}
}

func datetimeMathWeekday(input datetimeMathInput) toolResult {
	timestamp, invalid := parseRequiredRFC3339(input.Timestamp, "timestamp")
	if invalid != nil {
		return *invalid
	}

	return toolResult{
		Status:  "ok",
		Summary: "Weekday resolved",
		Data: map[string]any{
			"operation":     "weekday",
			"timestamp":     timestamp.Format(time.RFC3339),
			"weekday":       timestamp.Weekday().String(),
			"weekday_index": isoWeekdayIndex(timestamp.Weekday()),
		},
	}
}

func datetimeMathConvertTimezone(input datetimeMathInput) toolResult {
	timestamp, invalid := parseRequiredRFC3339(input.Timestamp, "timestamp")
	if invalid != nil {
		return *invalid
	}

	location, invalid := loadRequiredTimezone(input.TargetTimezone, "target_timezone")
	if invalid != nil {
		return *invalid
	}

	converted := timestamp.In(location)

	return toolResult{
		Status:  "ok",
		Summary: "Timezone converted",
		Data: map[string]any{
			"operation":       "convert_timezone",
			"input":           timestamp.Format(time.RFC3339),
			"target_timezone": input.TargetTimezone,
			"result":          converted.Format(time.RFC3339),
		},
	}
}

func (input datetimeMathInput) hasShiftFields() bool {
	return input.Years != nil || input.Months != nil || input.Days != nil ||
		input.Hours != nil || input.Minutes != nil || input.Seconds != nil
}

func (input datetimeMathInput) shiftValue(value *int) int {
	if value == nil {
		return 0
	}

	return *value
}
