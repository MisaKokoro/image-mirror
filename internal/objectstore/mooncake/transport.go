package mooncake

import "fmt"

// DefaultProtocol is used by existing configurations that omit the transport.
const DefaultProtocol = "tcp"

// sdkTransport contains the transport-specific arguments to mooncake_store_setup.
// All reads on the resulting handle use the transport selected at setup.
type sdkTransport struct {
	protocol   string
	deviceName string
}

// Open selects a transport once for the lifetime of the client.
func Open(cfg Config) (Client, error) {
	switch cfg.Protocol {
	case "", DefaultProtocol:
		return openSDK(cfg, sdkTransport{protocol: DefaultProtocol})
	default:
		return nil, fmt.Errorf("unsupported Mooncake protocol %q (supported: tcp)", cfg.Protocol)
	}
}
