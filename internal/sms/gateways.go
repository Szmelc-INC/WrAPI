package sms

import "context"

// Sender is a free send-SMS gateway. There is no implementation yet, on
// purpose: every free gateway found so far is either dead, needs an
// account and a captcha, or sends one message a day, and an SMS reaches a
// real person's phone, so it needs a deliberate design (who may send, to
// whom, how often) before any code sends one.
//
// Candidates (researched 2026-12-27, not tried; nothing was sent):
//   - textbelt.com: HTTP POST /text {phone, message, key}; the public key
//     "textbelt" allows 1 free SMS a day per IP, more with a paid key.
//   - E-mail-to-SMS carrier gateways (number@carrier-domain): free, need
//     the recipient's carrier; most US carriers have shut theirs down.
//   - Polish web gateways ("bramki SMS", Orange/Plus/Play): now behind
//     subscriber logins and captchas; not usable anonymously.
//
// Texting from an account of one's own is package twonr, not a Sender: it
// sends only what the user confirmed, once, from a private number.
type Sender interface {
	Name() string
	About() string
	Send(ctx context.Context, to, text string) error
}

// Senders is every send-SMS gateway: none yet (see Sender).
func Senders() []Sender { return nil }
