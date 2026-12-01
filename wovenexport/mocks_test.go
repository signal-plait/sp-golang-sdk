package wovenexport_test

import (
	"github.com/signal-plait/sp-golang-sdk/wovenexport"
	"github.com/signal-plait/sp-golang-sdk/wovenexport/mocks"
)

// The shipped mock must satisfy the interface, so a customer's own tests compile.
var _ wovenexport.Service = (*mocks.MockService)(nil)
