package boards

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	fieldKey   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	requestID  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,120}$`)
	jsonNumber = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)
)

func invalid(message string) *Error {
	return &Error{Code: "work.invalid", Message: message}
}

func missing(id string) *Error {
	return &Error{Code: "work.not_found", Message: "The exact record is unavailable.", ID: id}
}

func checkVersion(id string, want, have int64, required bool) error {
	if want == 0 && required {
		return invalid("Supply the version returned by the detail read in if_version.")
	}
	if want != 0 && want != have {
		return &Error{Code: "work.conflict", Message: "The record changed.", ID: id,
			CurrentVersion: have, Hint: "Read the current detail before applying the edit again."}
	}
	return nil
}

func parseID(value string, prefix byte) (int64, error) {
	if len(value) < 2 || value[0] != prefix || value[1] < '1' || value[1] > '9' {
		return 0, invalid(fmt.Sprintf("Use an exact %c ID.", prefix))
	}
	n, err := strconv.ParseInt(value[1:], 10, 64)
	if err != nil {
		return 0, invalid(fmt.Sprintf("Use an exact %c ID.", prefix))
	}
	return n, nil
}

func recordID(prefix byte, id int64) string {
	if id == 0 {
		return ""
	}
	return string(prefix) + strconv.FormatInt(id, 10)
}

func textFits(value string, max int) bool {
	return len(value) <= max && utf8.ValidString(value) && !strings.ContainsRune(value, 0)
}

func titleInput(title *string) (string, error) {
	if title == nil || strings.TrimSpace(*title) == "" || !textFits(*title, 300) {
		return "", invalid("Supply a title between 1 and 300 bytes.")
	}
	return strings.TrimSpace(*title), nil
}

func optionalText(raw json.RawMessage, max int, name string) (string, error) {
	var value string
	if raw != nil && (json.Unmarshal(raw, &value) != nil || !textFits(value, max)) {
		return "", invalid(fmt.Sprintf("%s must be null or text of at most %d bytes.", name, max))
	}
	return value, nil
}

func tagsInput(tags *[]string) ([]string, error) {
	result := []string{}
	if tags == nil {
		return result, nil
	}
	if len(*tags) > 40 {
		return nil, invalid("Use at most 40 tags.")
	}
	for _, tag := range *tags {
		tag = strings.TrimSpace(tag)
		if tag == "" || !textFits(tag, 80) {
			return nil, invalid("Tags must contain 1 to 80 bytes.")
		}
		if !slices.Contains(result, tag) {
			result = append(result, tag)
		}
	}
	return result, nil
}

func validDate(value string) bool {
	parsed, err := time.Parse(time.DateOnly, value)
	return err == nil && parsed.Year() > 0 && parsed.Year() <= 9999 && parsed.Format(time.DateOnly) == value
}

func mergeFields(base map[string]Field, patch map[string]*Field) error {
	const reserved = " id title purpose inbox filed filed_at version tags body notes due_date assignee status completed_at board board_id values fields created_at updated_at open_count done_count question needs links backlinks referenced "
	if len(patch) > 40 {
		return invalid("Use at most 40 field definitions per board.")
	}
	for key, field := range patch {
		if !fieldKey.MatchString(key) || strings.Contains(reserved, " "+key+" ") {
			return &Error{Code: "work.invalid_field", Message: "Use a lowercase key that does not name a built-in field.", Field: key}
		}
		if field == nil {
			delete(base, key)
			continue
		}
		switch field.Type {
		case "choice":
			seen := map[string]bool{}
			for _, option := range field.Options {
				if strings.TrimSpace(option) == "" || !textFits(option, 120) || seen[option] {
					return invalid("Choice options must be distinct nonempty text of at most 120 bytes.")
				}
				seen[option] = true
			}
			if len(seen) == 0 || len(seen) > 40 {
				return invalid("A choice field needs between 1 and 40 options.")
			}
		case "text", "number", "boolean", "date":
			if len(field.Options) != 0 {
				return invalid("Only choice fields accept options.")
			}
		default:
			return invalid("Field types are text, number, boolean, date and choice.")
		}
		base[key] = *field
	}
	if len(base) > 40 {
		return invalid("Use at most 40 field definitions per board.")
	}
	return nil
}

func validateValue(key string, raw json.RawMessage, field Field, boardID string) error {
	raw = bytes.TrimSpace(raw)
	var str string
	valid := false
	switch field.Type {
	case "text", "choice", "date":
		valid = len(raw) > 0 && raw[0] == '"' && json.Unmarshal(raw, &str) == nil && textFits(str, 1000)
		if field.Type == "choice" {
			valid = valid && slices.Contains(field.Options, str)
		}
		if field.Type == "date" {
			valid = valid && validDate(str)
		}
	case "number":
		number, err := strconv.ParseFloat(string(raw), 64)
		// Reject an overflow or an underflow that would erase the submitted value.
		valid = len(raw) <= 64 && jsonNumber.Match(raw) && err == nil
		if valid && number == 0 {
			mantissa := strings.FieldsFunc(string(raw), func(r rune) bool { return r == 'e' || r == 'E' })[0]
			valid = !strings.ContainsAny(mantissa, "123456789")
		}
	case "boolean":
		valid = string(raw) == "true" || string(raw) == "false"
	}
	if !valid {
		message := "That field is not defined on the home board."
		if field.Type != "" {
			message = "The value must match the home board's " + field.Type + " field."
		}
		return &Error{Code: "work.invalid_field", Message: message, Field: key, Choices: field.Options,
			Hint: "loom work board show " + boardID + " --json"}
	}
	return nil
}

func applyValues(values, patch map[string]json.RawMessage, fields map[string]Field, boardID string) error {
	if len(patch) > 40 {
		return invalid("Edit at most 40 values at a time.")
	}
	for key, value := range patch {
		if string(bytes.TrimSpace(value)) == "null" {
			if _, hadValue := values[key]; !hadValue {
				if _, exists := fields[key]; !exists {
					return validateValue(key, value, Field{}, boardID)
				}
			}
			delete(values, key)
			continue
		}
		if err := validateValue(key, value, fields[key], boardID); err != nil {
			return err
		}
		values[key] = value
	}
	return nil
}

// ValidateID rejects fuzzy or path-shaped write targets at client entry points.
func ValidateID(id string, prefix byte) error {
	_, err := parseID(id, prefix)
	return err
}
