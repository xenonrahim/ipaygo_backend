package services

import (
	"errors"
	"net/http"
)

// ServiceError carries an HTTP status code and user-safe message for controllers.
type ServiceError struct {
	Status  int
	Message string
	Err     error
}

func (e *ServiceError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return "service error"
}

func (e *ServiceError) Unwrap() error { return e.Err }

func NewError(status int, message string) error {
	return &ServiceError{Status: status, Message: message}
}

func WrapError(status int, message string, err error) error {
	return &ServiceError{Status: status, Message: message, Err: err}
}

// HTTPStatusAndMessage extracts the HTTP status and message from any error.
func HTTPStatusAndMessage(err error) (int, string) {
	var se *ServiceError
	if errors.As(err, &se) {
		return se.Status, se.Message
	}
	return http.StatusInternalServerError, "internal server error"
}
