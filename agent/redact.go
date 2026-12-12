package agent

import (
	"errors"
	"net/url"
)

const redactedInvalidURL = "<invalid gateway URL>"

// RedactedGatewayURL returns the Gateway URL with any userinfo password
// masked, safe for logs. A URL that does not parse as scheme://authority is
// replaced entirely because its userinfo cannot be located reliably.
func (c Config) RedactedGatewayURL() string {
	u, err := url.Parse(c.GatewayURL)
	if err != nil || u.Opaque != "" {
		return redactedInvalidURL
	}
	return u.Redacted()
}

// redactGatewayErr keeps a dial error from echoing an unparsable Gateway URL,
// which the parse error quotes verbatim. For a parsable URL net/http already
// masks the password in the dial error.
func (c Config) redactGatewayErr(err error) error {
	if err == nil {
		return nil
	}
	if _, perr := url.Parse(c.GatewayURL); perr != nil {
		return errors.New("failed to WebSocket dial: " + redactedInvalidURL)
	}
	return err
}
