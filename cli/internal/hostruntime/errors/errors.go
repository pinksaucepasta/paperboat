// Package errors is the machine service's error type: a stable code with a message for the person.
package errors

type Code string

type Error struct {
	Code       Code           `json:"code"`
	Message    string         `json:"message"`
	RequestID  string         `json:"requestId"`
	Retryable  bool           `json:"retryable"`
	RetryAfter uint64         `json:"retryAfterMs,omitempty"`
	Recovery   string         `json:"recovery,omitempty"`
	Details    map[string]any `json:"details,omitempty"`
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Message }
