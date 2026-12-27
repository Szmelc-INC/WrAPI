package sms

// Receivers is every receive-SMS site. Adding one means adding it here;
// nothing else changes.
//
// Live on 2026-12-27: receivesms.co lists numbers with messages.
// smstome.com lists numbers but every page tried was empty, and
// receive-smss.com and sms24.me answer 403 (Cloudflare), so they are not
// here.
func Receivers() []Receiver {
	return []Receiver{
		&ReceiveSMS{},
	}
}
