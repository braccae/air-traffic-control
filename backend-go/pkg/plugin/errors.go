package plugin

import "errors"

// ErrInvalidInput marks a plugin error caused by invalid operator input, so
// HTTP handlers can answer 4xx instead of treating it as a server failure.
// Plugins wrap it with %w.
var ErrInvalidInput = errors.New("invalid input")
