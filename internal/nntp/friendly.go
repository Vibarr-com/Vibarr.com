package nntp

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"os"
	"regexp"
	"strings"
	"syscall"
)

var reProviderReply = regexp.MustCompile(`\((\d{3} [^)]{1,160})\)`)

// providerReply extracts the provider's own status line ("481 Account expired") when the error carries one.
func providerReply(err error) string {
	if m := reProviderReply.FindStringSubmatch(err.Error()); len(m) == 2 {
		return ` Your provider said: "` + strings.TrimSpace(m[1]) + `".`
	}
	return ""
}

// FriendlyError turns an NNTP or network error into plain English a newcomer can act on.
// It never includes raw Go error text; the provider's own reply is quoted when there is one.
func FriendlyError(err error) string {
	if err == nil {
		return ""
	}
	var (
		dnsErr      *net.DNSError
		certInvalid x509.CertificateInvalidError
		hostErr     x509.HostnameError
		unknownCA   x509.UnknownAuthorityError
		recHdr      tls.RecordHeaderError
		netErr      net.Error
	)
	low := strings.ToLower(err.Error())
	switch {
	case errors.Is(err, ErrAuthFailed):
		return "Your Usenet provider rejected the username or password. Check them under Settings → Downloaders (an expired or used-up account gives the same answer)." + providerReply(err)
	case errors.Is(err, ErrTooManyConns):
		return "Your Usenet provider says too many connections are open on your account. Lower Max Simultaneous Connections under Settings → Downloaders, or close other apps that use the same account." + providerReply(err)
	case errors.As(err, &dnsErr):
		return "The Usenet server name could not be found. Check the Host under Settings → Downloaders for typos, and check your internet connection."
	case errors.As(err, &certInvalid) && certInvalid.Reason == x509.Expired, strings.Contains(low, "certificate has expired"), strings.Contains(low, "certificate is expired"):
		return "The Usenet server's security certificate has expired, so Vibarr refused the secure connection. This is a problem on the provider's side (or the clock on this computer is wrong)."
	case errors.As(err, &hostErr):
		return "The Usenet server's security certificate is for a different server name. Check the Host under Settings → Downloaders and use the exact name your provider gives for SSL."
	case errors.As(err, &unknownCA), errors.As(err, &certInvalid), strings.Contains(low, "certificate"):
		return "Vibarr could not verify the Usenet server's security certificate, so it refused the secure connection. Check the Host and Port, or ask your provider for their SSL server name."
	case errors.As(err, &recHdr), strings.Contains(low, "first record does not look like a tls handshake"):
		return "The Usenet server did not answer with SSL on this port. SSL normally uses port 563; port 119 is for connections without SSL."
	case strings.Contains(low, "tls") && strings.Contains(low, "handshake"):
		return "The secure (SSL) connection to the Usenet server could not be set up. Check the Port (563 for SSL, 119 without SSL)."
	case errors.Is(err, syscall.ECONNREFUSED):
		return "The Usenet server refused the connection. Check the Host and Port under Settings → Downloaders (563 for SSL, 119 without SSL)."
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return "The Usenet server did not answer in time. It may be down, the Port may be wrong, or your network or firewall may be blocking it."
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "The connection to the Usenet server dropped. This is usually a short network or provider hiccup."
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH):
		return "This computer has no network route to the Usenet server. Check your internet or VPN connection."
	case errors.Is(err, ErrServerUnreachable):
		return "The Usenet server turned the connection away." + providerReply(err)
	}
	return "Vibarr could not talk to the Usenet server." + providerReply(err)
}

// friendlyError carries a plain-English message for the user while keeping the original error
// available to errors.Is / errors.As.
type friendlyError struct {
	msg string
	err error
}

func (e *friendlyError) Error() string { return e.msg }
func (e *friendlyError) Unwrap() error { return e.err }
