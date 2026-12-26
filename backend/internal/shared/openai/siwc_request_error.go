package openai

import "errors"

// SIWCRequestNotSentError marks failures that happen before the token POST is
// started. Only this narrow class permits the owning refresh intent to roll
// back and make the original refresh token retryable.
type SIWCRequestNotSentError struct{ Err error }

func (e *SIWCRequestNotSentError) Error() string {
	if e == nil || e.Err == nil {
		return "SIWC token request was not sent"
	}
	return e.Err.Error()
}
func (e *SIWCRequestNotSentError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}
func MarkSIWCRequestNotSent(err error) error {
	if err == nil {
		return nil
	}
	var marked *SIWCRequestNotSentError
	if errors.As(err, &marked) {
		return err
	}
	return &SIWCRequestNotSentError{Err: err}
}
