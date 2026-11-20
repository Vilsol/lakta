// Package grpcclient provides a lakta module for gRPC client connections.
//
// Default client keepalive parameters are applied: ClientParameters{Time 30s,
// Timeout 20s, PermitWithoutStream false}.
//
// A call made while serving a request forwards that request's ID
// (lakta.RequestID) as x-request-id metadata, unless
// WithRequestIDPropagation(false) is given.
package grpcclient
