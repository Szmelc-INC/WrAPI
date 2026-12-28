package browser

import (
	"context"
	"fmt"
	"os"
	"strings"

	"wrapi/internal/crx"
	"wrapi/internal/engine"
)

var theExt = arg("ext", "string!", "id, or the name or a part of it")

// onExt makes an operation of a function on an installed extension.
func onExt(fn func(ctx context.Context, env *Env, x *engine.Extension) (any, error)) func(context.Context, *Env, Args) (any, error) {
	return func(ctx context.Context, env *Env, a Args) (any, error) {
		x, err := env.Engine.FindExtension(ctx, a.Str("ext"))
		if err != nil {
			return nil, err
		}
		return fn(ctx, env, x)
	}
}

var extOps = []Op{
	{Area: "ext", Verb: "list", About: "installed extensions", Columns: []string{"id", "name", "version", "enabled", "source", "error"},
		run: func(ctx context.Context, env *Env, _ Args) (any, error) { return env.Engine.Extensions(ctx) }},
	{Area: "ext", Verb: "search", About: "search the Chrome Web Store", Columns: []string{"id", "name", "rating", "users", "about"}, Args: []Arg{arg("query", "string!", "words")},
		run: func(ctx context.Context, _ *Env, a Args) (any, error) {
			return crx.WebStore.Search(ctx, a.Str("query"))
		}},
	{Area: "ext", Verb: "add", About: "install an extension", Args: []Arg{arg("source", "file!", "id or address in the Chrome Web Store, a .crx or .zip file or its address, or a directory with a manifest.json")},
		run: func(ctx context.Context, env *Env, a Args) (any, error) { return install(ctx, env, a.Str("source")) }},
	{Area: "ext", Verb: "update", About: "install newer versions from the Chrome Web Store", Columns: []string{"name", "was", "version", "error"}, Args: []Arg{arg("ext", "string", "only this one")},
		run: update},
	{Area: "ext", Verb: "enable", About: "turn an extension on", Args: []Arg{theExt}, run: onExt(func(ctx context.Context, env *Env, x *engine.Extension) (any, error) {
		return map[string]any{"enabled": x.Name}, env.Engine.EnableExtension(ctx, x.ID, true)
	})},
	{Area: "ext", Verb: "disable", About: "turn an extension off; its data stays", Args: []Arg{theExt}, run: onExt(func(ctx context.Context, env *Env, x *engine.Extension) (any, error) {
		return map[string]any{"disabled": x.Name}, env.Engine.EnableExtension(ctx, x.ID, false)
	})},
	{Area: "ext", Verb: "rm", About: "uninstall an extension with its data", Args: []Arg{theExt}, run: onExt(func(ctx context.Context, env *Env, x *engine.Extension) (any, error) {
		return map[string]any{"removed": x.Name, "id": x.ID}, env.Engine.RemoveExtension(ctx, x.ID)
	})},
	{Area: "ext", Verb: "open", About: "open the options or popup page of an extension as a tab, to set it up with the tabs commands", Args: []Arg{theExt}, run: onExt(func(ctx context.Context, env *Env, x *engine.Extension) (any, error) {
		if x.Page == "" {
			return nil, fmt.Errorf("%w: %s has neither an options nor a popup page", ErrArgs, x.Name)
		}
		return env.open(ctx, x.Page)
	})},
}

func install(ctx context.Context, env *Env, src string) (any, error) {
	id := src
	if s := crx.FromURL(src); s != "" {
		id = s
	}
	if crx.ValidID(id) {
		return fromStore(ctx, env, id)
	}
	if strings.HasPrefix(src, "https://") || strings.HasPrefix(src, "http://") {
		b, err := crx.Fetch(ctx, src)
		if err != nil {
			return nil, err
		}
		return fromPackage(ctx, env, src, b)
	}
	in, err := os.Stat(src)
	if err != nil {
		return nil, fmt.Errorf("%w: %q is neither an id nor an address of the store, nor a file or directory", ErrArgs, src)
	}
	if in.IsDir() {
		return env.Engine.InstallExtension(ctx, src, func(dir string) (*crx.Manifest, error) { return crx.Copy(src, dir) })
	}
	if in.Size() > 256<<20 {
		return nil, fmt.Errorf("%w: %s is too large", ErrArgs, src)
	}
	b, err := os.ReadFile(src)
	if err != nil {
		return nil, err
	}
	return fromPackage(ctx, env, src, b)
}

func fromPackage(ctx context.Context, env *Env, src string, b []byte) (any, error) {
	archive, key, err := crx.Open(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", src, err)
	}
	return env.Engine.InstallExtension(ctx, src, func(dir string) (*crx.Manifest, error) { return crx.Unpack(archive, key, dir) })
}

func fromStore(ctx context.Context, env *Env, id string) (*engine.Extension, error) {
	v, err := env.Engine.ChromiumVersion(ctx)
	if err != nil {
		return nil, err
	}
	archive, key, err := crx.WebStore.Get(ctx, id, v)
	if err != nil {
		return nil, err
	}
	return env.Engine.InstallExtension(ctx, engine.SourceStore, func(dir string) (*crx.Manifest, error) { return crx.Unpack(archive, key, dir) })
}

// update installs every extension of the store again whose version there is
// newer. One that is turned off stays off.
func update(ctx context.Context, env *Env, a Args) (any, error) {
	list, err := env.Engine.Extensions(ctx)
	if err != nil {
		return nil, err
	}
	if ref := a.Str("ext"); ref != "" {
		x, err := env.Engine.FindExtension(ctx, ref)
		if err != nil {
			return nil, err
		}
		if x.Source != engine.SourceStore {
			return nil, fmt.Errorf("%w: %s came from %s, not from the store: add it again", ErrArgs, x.Name, x.Source)
		}
		list = []engine.Extension{*x}
	}
	version, err := env.Engine.ChromiumVersion(ctx)
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, x := range list {
		if x.Source != engine.SourceStore {
			continue
		}
		row := map[string]any{"id": x.ID, "name": x.Name, "was": x.Version, "version": x.Version}
		out = append(out, row)
		if err := func() error {
			archive, key, err := crx.WebStore.Get(ctx, x.ID, version)
			if err != nil {
				return err
			}
			m, err := crx.Peek(archive)
			if err != nil || !crx.Newer(m.Version, x.Version) {
				return err
			}
			n, err := env.Engine.InstallExtension(ctx, engine.SourceStore, func(dir string) (*crx.Manifest, error) { return crx.Unpack(archive, key, dir) })
			if err != nil {
				return err
			}
			row["version"] = n.Version
			if !x.Enabled {
				return env.Engine.EnableExtension(ctx, x.ID, false)
			}
			return nil
		}(); err != nil {
			row["error"] = err.Error()
		}
	}
	return out, nil
}
