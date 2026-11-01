// Package mailclient opens a Mailbox API client from the environment. It is
// a thin layer over mailbox/apiclient, which does the sending.
package mailclient

import (
	"errors"
	"os"
	"strings"

	"example.invalid/legacy/mailbox/apiclient"
)

const (
	URLEnv   = "MAILBOX_URL"
	TokenEnv = "MAILBOX_TOKEN"

	// DefaultURL is Mailbox's address on the tailnet.
	DefaultURL = "https://mailbox.example.invalid"
)

// ErrNoToken means MAILBOX_TOKEN is unset. The key names the sender, so
// nothing can be sent without one.
var ErrNoToken = errors.New(TokenEnv + " is unset; Mailbox needs an API key to know who is sending")

// FromEnv returns a client for MAILBOX_URL (DefaultURL when unset) that
// authenticates with MAILBOX_TOKEN.
func FromEnv() (*apiclient.Client, error) {
	token := strings.TrimSpace(os.Getenv(TokenEnv))
	if token == "" {
		return nil, ErrNoToken
	}
	url := strings.TrimSpace(os.Getenv(URLEnv))
	if url == "" {
		url = DefaultURL
	}
	return apiclient.Open(url, token)
}
