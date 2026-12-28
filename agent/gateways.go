package agent

import "log"

// Gateways returns one Config per Gateway to connect to: c itself, plus a copy
// pointing at the second Gateway when that one is configured. An unusable
// second Gateway is logged and left out, so it does not stop the first from
// being connected. URLs are compared as strings: two spellings of one Gateway
// are not detected.
func (c Config) Gateways() []Config {
	gateways := []Config{c}
	switch {
	case c.GatewayURL2 == "":
	case c.DeviceSecret2 == "":
		log.Print("agent: GATEWAY_URL_2 is set without DEVICE_SECRET_2, ignoring the second Gateway")
	case c.GatewayURL2 == c.GatewayURL:
		log.Print("agent: GATEWAY_URL_2 equals GATEWAY_URL, ignoring the second Gateway")
	default:
		second := c
		second.GatewayURL, second.DeviceSecret = c.GatewayURL2, c.DeviceSecret2
		gateways = append(gateways, second)
	}
	return gateways
}
