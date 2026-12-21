package loomcli

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

func readCapabilityInput(inputText, inputFile string) (json.RawMessage, error) {
	inputText = strings.TrimSpace(inputText)
	inputFile = strings.TrimSpace(inputFile)
	if inputText != "" && inputFile != "" {
		return nil, fmt.Errorf("choose only one of --input or --input-file")
	}
	if inputFile != "" {
		raw, err := os.ReadFile(inputFile)
		if err != nil {
			return nil, err
		}
		inputText = string(raw)
	}
	if inputText == "" {
		return json.RawMessage(`{}`), nil
	}
	var object map[string]any
	if err := json.Unmarshal([]byte(inputText), &object); err != nil {
		return nil, err
	}
	if object == nil {
		return nil, fmt.Errorf("input must be a JSON object")
	}
	raw, err := json.Marshal(object)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}
