package routing

import (
	"errors"
	"strings"
)

type ExecutionFailure struct {
	Code    string
	Message string
	Err     error
}

func NewExecutionFailure(code, message string, err error) *ExecutionFailure {
	return &ExecutionFailure{
		Code:    strings.TrimSpace(code),
		Message: strings.TrimSpace(message),
		Err:     err,
	}
}

func (e *ExecutionFailure) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	if e.Code != "" {
		return e.Code
	}
	return "runtime execution failed"
}

func (e *ExecutionFailure) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func RuntimeFailureCode(err error) (string, string, bool) {
	var failure *ExecutionFailure
	if !errors.As(err, &failure) || failure == nil {
		return "", "", false
	}
	code := strings.TrimSpace(failure.Code)
	message := strings.TrimSpace(failure.Message)
	if message == "" && failure.Err != nil {
		message = failure.Err.Error()
	}
	if message == "" {
		message = code
	}
	if code == "" {
		code = "provider.execution_failed"
	}
	return code, message, true
}
