package mail

// Providers is every provider, in the order `auto` tries them. Adding a
// provider means adding it here; nothing else changes.
//
// Live on 2026-12-27: guerrillamail and tempmailio answer; mail.tm has no
// domains to hand out and 1secmail does not answer, so they come last.
func Providers() []Provider {
	return []Provider{
		&Guerrilla{},
		&TempMailIO{},
		&MailTM{},
		&OneSecMail{},
	}
}
