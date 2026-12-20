package engine

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/randr"
	"github.com/jezek/xgb/xproto"
)

// x11 places the window through the X11 window manager protocol (EWMH). All
// the big desktops speak it, also for X11 windows in their Wayland sessions,
// where no common protocol exists to control native windows. So the browser
// runs as an X11 client there (Xwayland).
type x11 struct {
	wm string // name of the window manager

	mu sync.Mutex
	// normal is the geometry to return to from mini mode, by window.
	normal map[xproto.Window]rect
}

type rect struct{ x, y, w, h int }

func init() { xgb.Logger.SetOutput(io.Discard) }

func detectX11() desktop {
	if os.Getenv("DISPLAY") == "" {
		return nil
	}
	c, err := xOpen()
	if err != nil {
		return nil
	}
	defer c.close()
	// On Wayland the connection may be what starts Xwayland; its window
	// manager needs a moment then.
	var wm string
	if settle(func() error {
		if wm = c.manager(); wm == "" {
			return errors.New("no window manager")
		}
		return nil
	}) != nil {
		return nil
	}
	// Hyprland answers here too, but only moves windows through hyprctl.
	if strings.Contains(wm, "Hyprland") {
		return nil
	}
	return &x11{wm: wm, normal: map[xproto.Window]rect{}}
}

func (d *x11) name() string  { return d.wm + " (X11)" }
func (*x11) args() []string  { return []string{"--ozone-platform=x11"} }
func (*x11) tabsRaise() bool { return true }

func (d *x11) find(class string) (*window, error) {
	c, err := xOpen()
	if err != nil {
		return nil, err
	}
	defer c.close()
	for _, id := range c.cardinals(c.root, "_NET_CLIENT_LIST") {
		if win := xproto.Window(id); hasClass(c.text(win, "WM_CLASS"), class) {
			return c.window(win), nil
		}
	}
	return nil, errNoWindow
}

// hasClass reads a WM_CLASS property: instance and class, each ending in NUL.
func hasClass(prop, class string) bool {
	for _, s := range strings.Split(prop, "\x00") {
		if s == class {
			return true
		}
	}
	return false
}

// control runs f with a connection and the X11 id of w.
func (d *x11) control(w *window, f func(c *xconn, win xproto.Window) error) error {
	var id uint32
	if _, err := fmt.Sscanf(w.id, "0x%x", &id); err != nil {
		return fmt.Errorf("window id %q: %w", w.id, err)
	}
	c, err := xOpen()
	if err != nil {
		return err
	}
	defer c.close()
	d.mu.Lock()
	defer d.mu.Unlock()
	return f(c, xproto.Window(id))
}

// park uses the dedicated workspace when the desktop has that many. Most
// have fewer (Plasma starts with one, GNOME adds them on demand) and adding
// some would change the user's setup: there the window is minimized.
func (d *x11) park(w *window, workspace int) error {
	return d.control(w, func(c *xconn, win xproto.Window) error {
		d.restore(c, win)
		if n := c.cardinal(c.root, "_NET_NUMBER_OF_DESKTOPS", 0); workspace >= 1 && workspace <= n {
			c.send(win, "_NET_WM_DESKTOP", uint32(workspace-1), fromPager)
			if settle(func() error {
				if c.window(win).workspace != workspace {
					return errors.New("not there yet")
				}
				return nil
			}) == nil {
				return nil
			}
		}
		c.send(win, "WM_CHANGE_STATE", iconicState)
		return settle(func() error {
			if !c.window(win).hidden {
				return errors.New("the window was not minimized")
			}
			return nil
		})
	})
}

// show brings the window to the workspace the user is on.
func (d *x11) show(w *window, _ int) error {
	return d.control(w, func(c *xconn, win xproto.Window) error {
		d.restore(c, win)
		return c.raise(win)
	})
}

func (d *x11) mini(w *window, width, height int) error {
	return d.control(w, func(c *xconn, win xproto.Window) error {
		if err := c.raise(win); err != nil {
			return err
		}
		c.state(win, false, "_NET_WM_STATE_MAXIMIZED_VERT", "_NET_WM_STATE_MAXIMIZED_HORZ")
		if _, ok := d.normal[win]; !ok {
			if r, err := c.geometry(win); err == nil {
				d.normal[win] = r
			}
		}
		// Windows overlap here: without this the bar is soon buried.
		c.state(win, true, "_NET_WM_STATE_ABOVE")
		area := c.area()
		return settle(func() error {
			// The browser may draw a shadow inside its window, and the
			// window manager a frame around it; neither counts as window.
			in, out := c.extents(win, "_GTK_FRAME_EXTENTS"), c.extents(win, "_NET_FRAME_EXTENTS")
			c.configure(win, rect{
				x: area.x + area.w - 10 - width - out.x - out.w - in.x,
				y: area.y + area.h - 10 - height - out.y - out.h - in.y,
				w: width + in.x + in.w,
				h: height + in.y + in.h,
			})
			time.Sleep(200 * time.Millisecond)
			now := c.window(win)
			if len(now.size) != 2 || now.size[0] > width+60 || now.size[1] > height+60 {
				return fmt.Errorf("the window stays at %v", now.size)
			}
			return nil
		})
	})
}

// restore undoes mini mode.
func (d *x11) restore(c *xconn, win xproto.Window) {
	if r, ok := d.normal[win]; ok {
		c.state(win, false, "_NET_WM_STATE_ABOVE")
		c.configure(win, r)
		delete(d.normal, win)
	}
}

// settle retries check for up to about three seconds: window managers act on
// requests in their own time.
func settle(check func() error) error {
	var err error
	for i := 0; i < 20; i++ {
		if err = check(); err == nil {
			return nil
		}
		time.Sleep(150 * time.Millisecond)
	}
	return err
}

// --- X11 connection ---

const (
	// fromPager marks requests as made for the user, so that focus stealing
	// prevention does not apply.
	fromPager     = 2
	iconicState   = 3
	allWorkspaces = 0xffffffff
)

// xconn is a short-lived connection: the X server may come and go.
type xconn struct {
	*xgb.Conn
	root  xproto.Window
	sw    int
	sh    int
	atoms map[string]xproto.Atom
}

func xOpen() (*xconn, error) {
	type result struct {
		conn *xgb.Conn
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		conn, err := xgb.NewConn()
		ch <- result{conn, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			return nil, fmt.Errorf("connecting to the X server: %w", r.err)
		}
		s := xproto.Setup(r.conn).DefaultScreen(r.conn)
		return &xconn{Conn: r.conn, root: s.Root, sw: int(s.WidthInPixels), sh: int(s.HeightInPixels), atoms: map[string]xproto.Atom{}}, nil
	case <-time.After(5 * time.Second):
		go func() {
			if r := <-ch; r.err == nil {
				r.conn.Close()
			}
		}()
		return nil, errors.New("connecting to the X server: timeout")
	}
}

func (c *xconn) close() { c.Conn.Close() }

func (c *xconn) atom(name string) xproto.Atom {
	if a, ok := c.atoms[name]; ok {
		return a
	}
	r, err := xproto.InternAtom(c.Conn, false, uint16(len(name)), name).Reply()
	if err != nil {
		return 0
	}
	c.atoms[name] = r.Atom
	return r.Atom
}

// prop reads a property of any type; nil when it is missing.
func (c *xconn) prop(win xproto.Window, name string) *xproto.GetPropertyReply {
	r, err := xproto.GetProperty(c.Conn, false, win, c.atom(name), xproto.GetPropertyTypeAny, 0, 1<<16).Reply()
	if err != nil {
		return nil
	}
	return r
}

func (c *xconn) text(win xproto.Window, name string) string {
	if r := c.prop(win, name); r != nil && r.Format == 8 {
		return string(r.Value)
	}
	return ""
}

func (c *xconn) cardinals(win xproto.Window, name string) []uint32 {
	r := c.prop(win, name)
	if r == nil || r.Format != 32 {
		return nil
	}
	var out []uint32
	for b := r.Value; len(b) >= 4; b = b[4:] {
		out = append(out, binary.LittleEndian.Uint32(b)) // xgb asks for this order
	}
	return out
}

func (c *xconn) cardinal(win xproto.Window, name string, missing int) int {
	if v := c.cardinals(win, name); len(v) > 0 {
		return int(v[0])
	}
	return missing
}

func (c *xconn) has(win xproto.Window, name, atom string) bool {
	want := uint32(c.atom(atom))
	for _, v := range c.cardinals(win, name) {
		if v == want {
			return true
		}
	}
	return false
}

// manager is the name of the running window manager, "" when there is none
// that can do what is needed here.
func (c *xconn) manager() string {
	check := c.cardinal(c.root, "_NET_SUPPORTING_WM_CHECK", 0)
	// The window id may be a leftover of a dead window manager.
	if check == 0 || c.cardinal(xproto.Window(check), "_NET_SUPPORTING_WM_CHECK", 0) != check {
		return ""
	}
	for _, need := range []string{"_NET_CLIENT_LIST", "_NET_ACTIVE_WINDOW"} {
		if !c.has(c.root, "_NET_SUPPORTED", need) {
			return ""
		}
	}
	if name := c.text(xproto.Window(check), "_NET_WM_NAME"); name != "" {
		return name
	}
	return "window manager"
}

// send asks the window manager to do something with win.
func (c *xconn) send(win xproto.Window, message string, data ...uint32) {
	values := make([]uint32, 5)
	copy(values, data)
	event := xproto.ClientMessageEvent{Format: 32, Window: win, Type: c.atom(message), Data: xproto.ClientMessageDataUnionData32New(values)}
	xproto.SendEventChecked(c.Conn, false, c.root, xproto.EventMaskSubstructureRedirect|xproto.EventMaskSubstructureNotify, string(event.Bytes())).Check()
}

// state adds or removes window states.
func (c *xconn) state(win xproto.Window, on bool, states ...string) {
	var add uint32
	if on {
		add = 1
	}
	data := []uint32{add, 0, 0, fromPager}
	for i, s := range states {
		data[i+1] = uint32(c.atom(s))
	}
	c.send(win, "_NET_WM_STATE", data...)
}

func (c *xconn) configure(win xproto.Window, r rect) {
	xproto.ConfigureWindowChecked(c.Conn, win,
		xproto.ConfigWindowX|xproto.ConfigWindowY|xproto.ConfigWindowWidth|xproto.ConfigWindowHeight,
		[]uint32{uint32(int32(r.x)), uint32(int32(r.y)), uint32(r.w), uint32(r.h)}).Check()
}

// raise brings the window to the current workspace and focuses it.
func (c *xconn) raise(win xproto.Window) error {
	// GNOME does not say which workspace is current before the first switch.
	if cur := c.cardinal(c.root, "_NET_CURRENT_DESKTOP", 0); c.window(win).workspace != cur+1 {
		c.send(win, "_NET_WM_DESKTOP", uint32(cur), fromPager)
	}
	return settle(func() error {
		c.send(win, "_NET_ACTIVE_WINDOW", fromPager)
		time.Sleep(100 * time.Millisecond)
		if c.window(win).hidden {
			return errors.New("the window stays hidden")
		}
		return nil
	})
}

// geometry is the window with its own shadow, in screen coordinates.
func (c *xconn) geometry(win xproto.Window) (rect, error) {
	g, err := xproto.GetGeometry(c.Conn, xproto.Drawable(win)).Reply()
	if err != nil {
		return rect{}, err
	}
	p, err := xproto.TranslateCoordinates(c.Conn, win, c.root, 0, 0).Reply()
	if err != nil {
		return rect{}, err
	}
	return rect{int(p.DstX), int(p.DstY), int(g.Width), int(g.Height)}, nil
}

// extents reads left, right, top, bottom as x=left, w=right, y=top, h=bottom.
func (c *xconn) extents(win xproto.Window, name string) rect {
	if v := c.cardinals(win, name); len(v) == 4 {
		return rect{x: int(v[0]), w: int(v[1]), y: int(v[2]), h: int(v[3])}
	}
	return rect{}
}

func (c *xconn) window(win xproto.Window) *window {
	w := &window{id: fmt.Sprintf("0x%x", uint32(win)), floating: true, title: c.text(win, "_NET_WM_NAME")}
	if n := c.cardinal(win, "_NET_WM_DESKTOP", -1); n >= 0 && n != allWorkspaces {
		w.workspace = n + 1
	}
	w.hidden = c.has(win, "_NET_WM_STATE", "_NET_WM_STATE_HIDDEN") || c.cardinal(win, "WM_STATE", 0) == iconicState
	if r, err := c.geometry(win); err == nil {
		in := c.extents(win, "_GTK_FRAME_EXTENTS")
		w.at, w.size = []int{r.x + in.x, r.y + in.y}, []int{r.w - in.x - in.w, r.h - in.y - in.h}
	}
	return w
}

// area is the primary monitor without panels.
func (c *xconn) area() rect {
	area := rect{0, 0, c.sw, c.sh}
	if randr.Init(c.Conn) == nil {
		if r, err := randr.GetMonitors(c.Conn, c.root, true).Reply(); err == nil {
			for i, m := range r.Monitors {
				if i == 0 || m.Primary {
					area = rect{int(m.X), int(m.Y), int(m.Width), int(m.Height)}
				}
			}
		}
	}
	// One entry per workspace, spanning all monitors.
	v := c.cardinals(c.root, "_NET_WORKAREA")
	if i := 4 * c.cardinal(c.root, "_NET_CURRENT_DESKTOP", 0); len(v) >= i+4 {
		area = area.intersect(rect{int(v[i]), int(v[i+1]), int(v[i+2]), int(v[i+3])})
	}
	return area
}

// intersect is the common part; r itself when there is none.
func (r rect) intersect(o rect) rect {
	x, y := max(r.x, o.x), max(r.y, o.y)
	w, h := min(r.x+r.w, o.x+o.w)-x, min(r.y+r.h, o.y+o.h)-y
	if w <= 0 || h <= 0 {
		return r
	}
	return rect{x, y, w, h}
}
