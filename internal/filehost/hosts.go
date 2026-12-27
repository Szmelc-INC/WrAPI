package filehost

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Catbox (catbox.moe) keeps files for good, up to 200 MB.
type Catbox struct {
	Base   string // default https://catbox.moe
	Client *http.Client
}

func (*Catbox) Name() string  { return "catbox" }
func (*Catbox) About() string { return "catbox.moe: permanent (no --expire), up to 200 MB" }

func (h *Catbox) Upload(ctx context.Context, f File, expire time.Duration) (Result, error) {
	if expire != 0 {
		return Result{}, ErrExpiry
	}
	u := base(h.Base, "https://catbox.moe") + "/user/api.php"
	data, err := post(ctx, h.Client, u, map[string]string{"reqtype": "fileupload"}, "fileToUpload", f)
	if err != nil {
		return Result{}, err
	}
	l, err := link(where(u), data)
	return Result{Host: h.Name(), URL: l, Name: f.Name, Size: len(f.Data)}, err
}

// Litterbox (litterbox.catbox.moe) keeps files for 1, 12, 24 or 72 hours,
// up to 1 GB.
type Litterbox struct {
	Base   string // default https://litterbox.catbox.moe
	Client *http.Client
}

func (*Litterbox) Name() string { return "litterbox" }
func (*Litterbox) About() string {
	return "litterbox.catbox.moe: 1h | 12h | 24h (default) | 72h, up to 1 GB"
}

func (h *Litterbox) Upload(ctx context.Context, f File, expire time.Duration) (Result, error) {
	life, err := roundUp(expire, 24*time.Hour, time.Hour, 12*time.Hour, 24*time.Hour, 72*time.Hour)
	if err != nil {
		return Result{}, err
	}
	u := base(h.Base, "https://litterbox.catbox.moe") + "/resources/internals/api.php"
	fields := map[string]string{"reqtype": "fileupload", "time": fmt.Sprintf("%dh", int(life.Hours()))}
	data, err := post(ctx, h.Client, u, fields, "fileToUpload", f)
	if err != nil {
		return Result{}, err
	}
	l, err := link(where(u), data)
	return Result{Host: h.Name(), URL: l, Name: f.Name, Size: len(f.Data), Expires: time.Now().Add(life).UTC()}, err
}

// ZeroX0 (0x0.st) keeps files for the hours asked for, or by default
// from 30 days to a year, longer the smaller they are; up to 512 MiB.
type ZeroX0 struct {
	Base   string // default https://0x0.st
	Client *http.Client
}

func (*ZeroX0) Name() string { return "0x0" }
func (*ZeroX0) About() string {
	return "0x0.st: any number of hours, default 30 days to 1 year by size, up to 512 MiB"
}

func (h *ZeroX0) Upload(ctx context.Context, f File, expire time.Duration) (Result, error) {
	if expire > 365*24*time.Hour {
		return Result{}, ErrExpiry
	}
	fields := map[string]string{}
	var exp time.Time
	if expire > 0 {
		hours := int((expire + time.Hour - 1) / time.Hour)
		fields["expires"] = strconv.Itoa(hours)
		exp = time.Now().Add(time.Duration(hours) * time.Hour).UTC()
	}
	u := base(h.Base, "https://0x0.st") + "/"
	data, err := post(ctx, h.Client, u, fields, "file", f)
	if err != nil {
		return Result{}, err
	}
	l, err := link(where(u), data)
	return Result{Host: h.Name(), URL: l, Name: f.Name, Size: len(f.Data), Expires: exp}, err
}

// TmpFiles (tmpfiles.org) keeps files for 60 minutes, up to 100 MB. The
// link is a download page: its direct /dl/ links are signed per visit.
type TmpFiles struct {
	Base   string // default https://tmpfiles.org
	Client *http.Client
}

func (*TmpFiles) Name() string  { return "tmpfiles" }
func (*TmpFiles) About() string { return "tmpfiles.org: 60 minutes, up to 100 MB" }

func (h *TmpFiles) Upload(ctx context.Context, f File, expire time.Duration) (Result, error) {
	if expire > time.Hour {
		return Result{}, ErrExpiry
	}
	u := base(h.Base, "https://tmpfiles.org") + "/api/v1/upload"
	data, err := post(ctx, h.Client, u, nil, "file", f)
	if err != nil {
		return Result{}, err
	}
	var out struct {
		Status string
		Data   struct{ URL string }
	}
	if err := json.Unmarshal(data, &out); err != nil || out.Status != "success" {
		return Result{}, fmt.Errorf("%s: unexpected answer: %s", where(u), snippet(data))
	}
	l, err := link(where(u), []byte(out.Data.URL))
	if err != nil {
		return Result{}, err
	}
	return Result{Host: h.Name(), URL: strings.Replace(l, "http://tmpfiles.org/", "https://tmpfiles.org/", 1), Name: f.Name, Size: len(f.Data), Expires: time.Now().Add(time.Hour).UTC()}, nil
}

// TempSh (temp.sh) keeps files for 3 days, up to 4 GB. The link is a
// download page; `curl -X POST LINK` fetches the file itself.
type TempSh struct {
	Base   string // default https://temp.sh
	Client *http.Client
}

func (*TempSh) Name() string  { return "tempsh" }
func (*TempSh) About() string { return "temp.sh: 3 days, up to 4 GB" }

func (h *TempSh) Upload(ctx context.Context, f File, expire time.Duration) (Result, error) {
	if expire > 72*time.Hour {
		return Result{}, ErrExpiry
	}
	u := base(h.Base, "https://temp.sh") + "/upload"
	data, err := post(ctx, h.Client, u, nil, "file", f)
	if err != nil {
		return Result{}, err
	}
	l, err := link(where(u), data)
	return Result{Host: h.Name(), URL: l, Name: f.Name, Size: len(f.Data), Expires: time.Now().Add(72 * time.Hour).UTC()}, err
}
