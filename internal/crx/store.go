package crx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Store is the Chrome Web Store. It has no public search API, so searches
// read the data its own page is built from.
type Store struct {
	Page     string // the store's web site
	Download string // its update service
	Client   *http.Client
}

// WebStore is the real one.
var WebStore = Store{
	Page:     "https://chromewebstore.google.com",
	Download: "https://clients2.google.com/service/update2/crx",
	Client:   &http.Client{Timeout: 2 * time.Minute},
}

// Item is an extension in the store.
type Item struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	About   string  `json:"about,omitempty"`
	Rating  float64 `json:"rating,omitempty"`
	Ratings int     `json:"ratings,omitempty"`
	Users   int     `json:"users,omitempty"`
	URL     string  `json:"url"`
}

// ErrStore marks answers of the store that make no sense to us.
var ErrStore = errors.New("the Chrome Web Store")

var (
	dataRE   = regexp.MustCompile(`(?s)AF_initDataCallback\(\{key: '[^']*', hash: '[^']*', data:(.*?), sideChannel: \{\}\}\);</script>`)
	storeURL = regexp.MustCompile(`^https?://(?:chromewebstore\.google\.com|chrome\.google\.com/webstore)/(?:.*/)?([a-p]{32})(?:[/?#]|$)`)
)

// FromURL returns the id in an address of the store, "" if it is none.
func FromURL(s string) string {
	if m := storeURL.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return ""
}

func (s Store) get(ctx context.Context, u string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept-Language", "en")
	resp, err := s.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusNotFound {
		return nil, errNone
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w answered HTTP %d", ErrStore, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = fmt.Errorf("%w sent more than %d MB", ErrStore, limit>>20)
	}
	return b, err
}

var errNone = errors.New("nothing there")

// Search looks for extensions.
func (s Store) Search(ctx context.Context, query string) ([]Item, error) {
	b, err := s.get(ctx, s.Page+"/search/"+url.PathEscape(query)+"?hl=en", 16<<20)
	if err != nil {
		return nil, err
	}
	items, known := s.items(b)
	if len(items) == 0 && !known {
		return nil, fmt.Errorf("%w changed its search page and cannot be read; search at %s and install by id", ErrStore, s.Page)
	}
	return items, nil
}

// items finds the entries in the data of a page: lists that begin with an
// extension id, an icon and a name. known: the page had such data.
func (s Store) items(page []byte) (out []Item, known bool) {
	seen := map[string]bool{}
	var walk func(v any)
	walk = func(v any) {
		l, ok := v.([]any)
		if !ok {
			return
		}
		if len(l) > 6 {
			id, _ := l[0].(string)
			icon, _ := l[1].(string)
			name, _ := l[2].(string)
			if ValidID(id) && strings.HasPrefix(icon, "http") && name != "" {
				if !seen[id] {
					seen[id] = true
					it := Item{ID: id, Name: name, URL: s.Page + "/detail/" + id}
					it.Rating, _ = l[3].(float64)
					it.Ratings = whole(l[4])
					it.About, _ = l[6].(string)
					if len(l) > 14 {
						it.Users = whole(l[14])
					}
					out = append(out, it)
				}
				return
			}
		}
		for _, e := range l {
			walk(e)
		}
	}
	for _, m := range dataRE.FindAllSubmatch(page, -1) {
		var v any
		if json.Unmarshal(m[1], &v) == nil {
			known = true
			walk(v)
		}
	}
	return out, known
}

func whole(v any) int {
	f, _ := v.(float64)
	return int(f)
}

// Get downloads an extension for a Chromium version ("143.0.0.0") and
// returns its archive and key. The package must be signed for that id.
func (s Store) Get(ctx context.Context, id, chromium string) (archive, key []byte, err error) {
	if !ValidID(id) {
		return nil, nil, fmt.Errorf("%w: %q is no extension id", ErrBad, id)
	}
	q := url.Values{"response": {"redirect"}, "prodversion": {chromium}, "acceptformat": {"crx2,crx3"}, "x": {"id=" + id + "&uc"}}
	b, err := s.get(ctx, s.Download+"?"+q.Encode(), maxPacked)
	if errors.Is(err, errNone) {
		return nil, nil, fmt.Errorf("%w has no extension %s for Chromium %s", ErrStore, id, chromium)
	}
	if err != nil {
		return nil, nil, err
	}
	archive, key, err = Open(b)
	if err != nil {
		return nil, nil, err
	}
	if key == nil || ID(key) != id {
		return nil, nil, fmt.Errorf("%w: the package is not signed for %s", ErrBad, id)
	}
	return archive, key, nil
}

// Fetch downloads a package from any address.
func Fetch(ctx context.Context, u string) ([]byte, error) {
	b, err := WebStore.get(ctx, u, maxPacked)
	if errors.Is(err, errNone) {
		return nil, fmt.Errorf("%s: there is nothing", u)
	}
	return b, err
}

// Newer reports whether version a is higher than b ("1.10.2" > "1.9").
func Newer(a, b string) bool {
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < max(len(x), len(y)); i++ {
		var n, m int
		if i < len(x) {
			_, _ = fmt.Sscan(x[i], &n)
		}
		if i < len(y) {
			_, _ = fmt.Sscan(y[i], &m)
		}
		if n != m {
			return n > m
		}
	}
	return false
}
