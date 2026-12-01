package connection_test

import (
	"github.com/signal-plait/sp-golang-sdk/connection"
	"github.com/signal-plait/sp-golang-sdk/connection/mocks"
)

// The shipped mock must satisfy the interface, so a customer's own tests compile.
var _ connection.Connection = (*mocks.MockConnection)(nil)
