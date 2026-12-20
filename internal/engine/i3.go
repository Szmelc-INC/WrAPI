package engine

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// i3 places the window on sway and i3, which share one IPC protocol. Like on
// Hyprland, the window is parked on a workspace of its own.
type i3 struct {
	socket string
	title  string
}

// Message types of the i3 IPC protocol.
const (
	i3Command    = 0
	i3Workspaces = 1
	i3Tree       = 4
	i3Version    = 7
)

func detectI3() desktop {
	sockets := []string{os.Getenv("SWAYSOCK"), os.Getenv("I3SOCK")}
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		for _, pattern := range []string{"sway-ipc.*.sock", "i3/ipc-socket.*"} {
			found, _ := filepath.Glob(filepath.Join(dir, pattern))
			sockets = append(sockets, found...)
		}
	}
	for _, socket := range sockets {
		if socket == "" {
			continue
		}
		var version struct {
			Text string `json:"human_readable"`
			// Variant is set by sway only.
			Variant string `json:"variant"`
		}
		d := i3{socket: socket, title: "i3"}
		if d.ask(i3Version, "", &version) != nil {
			continue
		}
		if version.Variant != "" || strings.Contains(socket, "sway-ipc") {
			d.title = "sway"
		}
		return d
	}
	return nil
}

func (d i3) name() string  { return d.title }
func (i3) args() []string  { return nil }
func (i3) tabsRaise() bool { return false }

// ask sends one message and decodes the reply.
func (d i3) ask(kind uint32, payload string, out any) error {
	conn, err := net.DialTimeout("unix", d.socket, 2*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	const magic = "i3-ipc"
	msg := []byte(magic)
	msg = binary.NativeEndian.AppendUint32(msg, uint32(len(payload)))
	msg = binary.NativeEndian.AppendUint32(msg, kind)
	if _, err := conn.Write(append(msg, payload...)); err != nil {
		return err
	}
	head := make([]byte, len(magic)+8)
	if _, err := io.ReadFull(conn, head); err != nil {
		return err
	}
	size := binary.NativeEndian.Uint32(head[len(magic):])
	if string(head[:len(magic)]) != magic || size > 64<<20 {
		return errors.New("not an i3 IPC reply")
	}
	body := make([]byte, size)
	if _, err := io.ReadFull(conn, body); err != nil {
		return err
	}
	return json.Unmarshal(body, out)
}

// run executes commands on one window.
func (d i3) run(w *window, commands ...string) error {
	var results []struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
	}
	if err := d.ask(i3Command, "[con_id="+w.id+"] "+strings.Join(commands, ", "), &results); err != nil {
		return err
	}
	for _, r := range results {
		if !r.Success {
			return fmt.Errorf("%s refused a command: %s", d.title, r.Error)
		}
	}
	return nil
}

type i3Rect struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

type i3Node struct {
	ID    int64  `json:"id"`
	Type  string `json:"type"`
	Name  string `json:"name"`
	Num   *int   `json:"num"`
	AppID string `json:"app_id"` // Wayland windows
	Props struct {
		Class string `json:"class"`
	} `json:"window_properties"` // X11 windows
	Rect     i3Rect   `json:"rect"`
	Nodes    []i3Node `json:"nodes"`
	Floating []i3Node `json:"floating_nodes"`
}

// search looks for the window below n, which lies on workspace.
func (n *i3Node) search(class string, workspace int, floating bool) *window {
	if n.Type == "workspace" {
		workspace = 0
		if n.Num != nil && *n.Num > 0 {
			workspace = *n.Num
		}
	}
	if n.AppID == class || n.Props.Class == class {
		return &window{
			id: fmt.Sprint(n.ID), title: n.Name, workspace: workspace, floating: floating,
			at: []int{n.Rect.X, n.Rect.Y}, size: []int{n.Rect.Width, n.Rect.Height},
		}
	}
	for i := range n.Nodes {
		if w := n.Nodes[i].search(class, workspace, floating); w != nil {
			return w
		}
	}
	for i := range n.Floating {
		if w := n.Floating[i].search(class, workspace, true); w != nil {
			return w
		}
	}
	return nil
}

func (d i3) find(class string) (*window, error) {
	var root i3Node
	if err := d.ask(i3Tree, "", &root); err != nil {
		return nil, err
	}
	if w := root.search(class, 0, false); w != nil {
		return w, nil
	}
	return nil, errNoWindow
}

// to is the command that moves a window to a numbered workspace.
func (i3) to(workspace int) string {
	return fmt.Sprintf("move --no-auto-back-and-forth container to workspace number %d", workspace)
}

func (d i3) park(w *window, workspace int) error {
	if err := d.run(w, "floating disable", d.to(workspace)); err != nil {
		return err
	}
	return settle(func() error {
		now, err := d.find(WindowClass)
		if err == nil && now.workspace != workspace {
			err = fmt.Errorf("the window did not move to workspace %d", workspace)
		}
		return err
	})
}

func (d i3) show(w *window, workspace int) error {
	return d.run(w, "floating disable", d.to(workspace), "focus")
}

func (d i3) mini(w *window, width, height int) error {
	var spaces []struct {
		Num     int    `json:"num"`
		Name    string `json:"name"`
		Focused bool   `json:"focused"`
		Rect    i3Rect `json:"rect"` // without bars
	}
	if err := d.ask(i3Workspaces, "", &spaces); err != nil {
		return err
	}
	for _, s := range spaces {
		if !s.Focused {
			continue
		}
		x, y := s.Rect.X+s.Rect.Width-width-10, s.Rect.Y+s.Rect.Height-height-10
		name := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s.Name)
		if err := d.run(w,
			`move --no-auto-back-and-forth container to workspace "`+name+`"`,
			"floating enable",
			fmt.Sprintf("resize set width %d px height %d px", width, height),
			fmt.Sprintf("move absolute position %d px %d px", x, y)); err != nil {
			return err
		}
		return settle(func() error {
			now, err := d.find(WindowClass)
			if err == nil && (!now.floating || now.size[0] > width+60 || now.size[1] > height+60) {
				err = fmt.Errorf("the window is %dx%d", now.size[0], now.size[1])
			}
			return err
		})
	}
	return errors.New("no focused workspace")
}
