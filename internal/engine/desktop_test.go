package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	pw "github.com/mxschmitt/playwright-go"
)

func TestHasClass(t *testing.T) {
	for prop, want := range map[string]bool{
		"chromium (/home/x/wrapi)\x00wrapi\x00": true,
		"wrapi\x00Chromium\x00":                 true,
		"wrapi-notes\x00Notes\x00":              false,
		"":                                      false,
	} {
		if got := hasClass(prop, "wrapi"); got != want {
			t.Errorf("hasClass(%q) = %v", prop, got)
		}
	}
}

func TestIntersect(t *testing.T) {
	monitor := rect{1920, 0, 1920, 1080}
	for _, c := range []struct{ workarea, want rect }{
		{rect{0, 0, 3840, 1040}, rect{1920, 0, 1920, 1040}},
		{rect{0, 0, 1920, 1080}, monitor}, // nothing in common
	} {
		if got := monitor.intersect(c.workarea); got != c.want {
			t.Errorf("intersect(%v) = %v, want %v", c.workarea, got, c.want)
		}
	}
}

func TestI3Search(t *testing.T) {
	const tree = `{"id":1,"type":"root","nodes":[{"id":2,"type":"output","nodes":[
	 {"id":3,"type":"workspace","num":1,"nodes":[{"id":4,"type":"con","app_id":"foot"}]},
	 {"id":5,"type":"workspace","num":8,"nodes":[{"id":6,"type":"con","app_id":"wrapi","name":"Chat","rect":{"x":1,"y":2,"width":3,"height":4}}],
	  "floating_nodes":[{"id":7,"type":"floating_con","app_id":null,"window_properties":{"class":"Old"}}]}]}]}`
	var root i3Node
	if err := json.Unmarshal([]byte(tree), &root); err != nil {
		t.Fatal(err)
	}
	if w := root.search("wrapi", 0, false); w == nil || w.id != "6" || w.workspace != 8 || w.floating || w.title != "Chat" || w.size[1] != 4 {
		t.Errorf("wayland window: %+v", w)
	}
	if w := root.search("Old", 0, false); w == nil || w.id != "7" || !w.floating {
		t.Errorf("x11 window: %+v", w)
	}
	if w := root.search("none", 0, false); w != nil {
		t.Errorf("found %+v", w)
	}
}

// TestDesktop places a real browser window on the desktop the test runs on:
// set WRAPI_E2E=desktop to run it (a nested or headless compositor will do).
func TestDesktop(t *testing.T) {
	if os.Getenv("WRAPI_E2E") != "desktop" {
		t.Skip("WRAPI_E2E is not set to desktop")
	}
	t.Run("chat while parked", func(t *testing.T) { testChatSite(t, ModeWorkspace) })
	t.Run("modes", func(t *testing.T) {
		e, err := Start(Config{Profile: "a", ProfileDir: filepath.Join(profileDir(t), "a"), WindowMode: ModeWorkspace, Workspace: 8, MiniWidth: 500, MiniHeight: 120})
		if err != nil {
			t.Fatal(err)
		}
		defer e.Close()
		state := func() map[string]any {
			t.Helper()
			s, err := e.WindowState()
			if err != nil || s["present"] != true {
				t.Fatalf("window: %v %v", s, err)
			}
			return s
		}
		t.Logf("launched: %v", state())
		hidden := func(s map[string]any) bool { return s["hidden"] == true || s["workspace"] == 8 }
		if !hidden(state()) {
			t.Error("the window is not parked")
		}
		// Opening tabs must neither fail nor bring the window back.
		page, err := e.newPage(e.ctx)
		for i := 0; i < 3 && err == nil; i++ {
			page, err = e.newPage(e.ctx)
		}
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		if s := state(); !hidden(s) {
			t.Errorf("a new tab brought the window back: %v", s)
		}
		frames, err := page.Evaluate(`() => new Promise(r => { let n = 0; const f = () => { n++; requestAnimationFrame(f); }; f(); setTimeout(() => r(n + ' frames/s, ' + document.visibilityState + ', ' + innerWidth + 'x' + innerHeight), 1000); })`)
		t.Logf("parked page: %v %v", frames, err)
		if _, err := page.Screenshot(pw.PageScreenshotOptions{Timeout: pw.Float(5000)}); err != nil {
			t.Errorf("screenshot while parked: %v", err)
		}
		if _, err := page.Goto("data:text/html,<button>Send</button>"); err != nil {
			t.Fatal(err)
		}
		// click must be fast and must not bring the window back.
		click := func() {
			t.Helper()
			for range 3 {
				start := time.Now()
				if err := page.Locator("button").Click(pw.LocatorClickOptions{Timeout: pw.Float(5000)}); err != nil {
					t.Error(err)
				}
				if d := time.Since(start); d > time.Second {
					t.Errorf("a click in the parked window took %v", d)
				}
			}
			time.Sleep(300 * time.Millisecond)
			if s := state(); !hidden(s) {
				t.Errorf("a click brought the window back: %v", s)
			}
		}
		click()
		for _, mode := range []string{ModeMini, ModeVisible, ModeMini, ModeVisible, ModeMini, ModeWorkspace, ModeMini, ModeWorkspace, ModeVisible} {
			s, err := e.Place(mode)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%s: %v", mode, s)
			if mode == ModeWorkspace {
				click()
			} else if err := page.BringToFront(); err != nil { // as a user may
				t.Error(err)
			}
			size, _ := s["size"].([]int)
			switch {
			case mode == ModeMini && s["desktop"] == "Hyprland" && s["mode"] == ModeWorkspace:
				// Documented: mini needs the focused workspace there.
			case s["mode"] != mode:
				t.Errorf("%s fell back to %v", mode, s["mode"])
			case mode == ModeWorkspace && !hidden(s), mode == ModeVisible && s["hidden"] == true:
				t.Errorf("%s: %v", mode, s)
			case mode == ModeMini && (len(size) != 2 || size[1] > 180), mode == ModeVisible && s["desktop"] != "Hyprland" && (len(size) != 2 || size[1] < 400):
				t.Errorf("%s has the wrong size: %v", mode, size)
			}
		}
	})
}
