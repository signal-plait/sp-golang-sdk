// Package connection is the auth-aware HTTP transport that backs the
// Signal Plait Go SDK.
//
// It owns one OAuth client_credentials credential, maintains a fresh
// access token via proactive refresh at 80% of the token's lifetime,
// serialises concurrent refresh attempts with singleflight, decorates
// outbound requests with the Bearer header, and applies a configurable
// retry policy on 5xx/429/network errors.
//
// Most users do not instantiate this package directly; they construct
// a [github.com/signal-plait/sp-golang-sdk.Client], which wires a
// Connection into the file-upload and woven-export services.
package connection
