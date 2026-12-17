package datacarrier

import "errors"

// ErrCarrierHTTPServer is a failure of the carrier HTTP server itself, not of one connection.
var ErrCarrierHTTPServer = errors.New("data carrier HTTP server reported an internal diagnostic")

var errCarrierConnection = errors.New("data carrier HTTP connection failed")
