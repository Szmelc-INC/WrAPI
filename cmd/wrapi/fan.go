package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"wrapi/internal/client"
	"wrapi/internal/driver"
)

// Asking several sites the same at once: -driver each and race of ask, agent
// and the MCP tools, as the ask steps of chains have them.

// errNoRoute is for commands that hold one conversation.
var errNoRoute = usageError("-driver each and race ask several sites at once, each in a conversation of its own: they go with wrapi ask, not with say or -session")

// fanned is what one site made of a question or task.
type fanned[T any] struct {
	site string
	out  T
	err  error
}

// routeSites names the sites of a routing mode. Those that cool down are left
// out, and named on stderr, while others are free: they would only fail, or
// keep an agent waiting.
func (x *cli) routeSites(ctx context.Context, mode, spec string) ([]string, error) {
	if driver.HasAuto(spec) {
		return nil, usageError(fmt.Sprintf("-driver %s:%s: auto picks one site at a time: name the sites, or use pool", mode, spec))
	}
	all, err := x.api().Drivers(ctx)
	if err != nil {
		return nil, err
	}
	sites, err := client.Sites(all, spec)
	if err != nil {
		return nil, fmt.Errorf("-driver %s:%s: %w", mode, spec, err)
	}
	var free, cooling []string
	for _, site := range sites {
		if slices.ContainsFunc(all, func(d client.Driver) bool { return d.ID == site && d.Status == "cooling" }) {
			cooling = append(cooling, site)
		} else {
			free = append(free, site)
		}
	}
	if len(free) == 0 || len(cooling) == 0 {
		return sites, nil
	}
	fmt.Fprintf(os.Stderr, "wrapi: left out, cooling down: %s\n", strings.Join(cooling, ", "))
	return free, nil
}

// fan asks every site at once and returns what they gave, in the order of the
// sites. In a race the first success stops the others, which are waited for,
// and is the only result. It fails only when every site does.
func fan[T any](ctx context.Context, mode string, sites []string, ask func(ctx context.Context, site string) (T, error)) ([]fanned[T], error) {
	run, stop := context.WithCancel(ctx)
	defer stop()
	results := make(chan int, len(sites))
	outs := make([]fanned[T], len(sites))
	for i, site := range sites {
		go func() {
			out, err := ask(run, site)
			outs[i] = fanned[T]{site, out, err}
			results <- i
		}()
	}
	winner, good := -1, 0
	for range sites {
		i := <-results
		if outs[i].err != nil {
			continue
		}
		good++
		if mode == driver.RouteRace && winner < 0 {
			winner = i
			stop()
		}
	}
	switch {
	case winner >= 0:
		return outs[winner : winner+1], nil
	case good > 0:
		return outs, nil
	case ctx.Err() != nil:
		return nil, ctx.Err()
	}
	errs := []error{errors.New("no site gave a valid answer")}
	for _, o := range outs {
		errs = append(errs, fmt.Errorf("%s: %w", o.site, o.err))
	}
	return nil, errors.Join(errs...)
}

// fanAsk sends one prompt to every site. An empty answer counts as a failure,
// in a race also one that the time limit cut short.
func (x *cli) fanAsk(ctx context.Context, mode string, sites []string, body map[string]any) ([]fanned[apiAnswer], error) {
	return fan(ctx, mode, sites, func(ctx context.Context, site string) (apiAnswer, error) {
		// One site each, so that a failover never brings two onto the same.
		own := maps.Clone(body)
		own["driver"] = site
		var out apiAnswer
		err := x.api().Call(ctx, "POST", "/v1/ask", own, &out)
		switch {
		case err != nil:
		case strings.TrimSpace(out.Answer) == "":
			err = errors.New("empty answer")
		case mode == driver.RouteRace && out.Partial:
			err = errors.New("the timeout cut the answer short")
		}
		return out, err
	})
}

// sections joins the answers of the sites, each under its name.
func sections[T any](outs []fanned[T], text func(T) string) string {
	var parts []string
	for _, o := range outs {
		if o.err == nil {
			parts = append(parts, "### "+o.site+"\n\n"+strings.TrimSpace(text(o.out)))
		}
	}
	return strings.Join(parts, "\n\n")
}

// failures lists the sites that gave nothing.
func failures[T any](outs []fanned[T]) []string {
	var list []string
	for _, o := range outs {
		if o.err != nil {
			list = append(list, fmt.Sprintf("%s: %v", o.site, o.err))
		}
	}
	return list
}

// printEach prints the answers of -driver each.
func (x *cli) printEach(outs []fanned[apiAnswer], sources bool) error {
	if x.json {
		list := make([]apiAnswer, len(outs))
		for i, o := range outs {
			list[i] = o.out
			list[i].Driver = o.site
			if o.err != nil {
				list[i].Error = o.err.Error()
			}
		}
		return printJSON(list)
	}
	first := true
	for _, o := range outs {
		if o.err != nil {
			fmt.Fprintf(os.Stderr, "wrapi: %s: %v\n", o.site, o.err)
			continue
		}
		if !first {
			fmt.Println()
		}
		first = false
		fmt.Printf("### %s\n\n%s\n", o.site, strings.TrimSpace(o.out.Answer))
		if o.out.Partial {
			fmt.Fprintf(os.Stderr, "wrapi: %s: the timeout cut this answer short\n", o.site)
		}
		if sources {
			printSources(o.out)
		}
	}
	return nil
}

// answerText is an answer as the MCP tools return it.
func answerText(out apiAnswer, sources bool) string {
	text := out.Answer
	if out.Partial {
		text += "\n\n[cut short by the time limit]"
	}
	if sources && len(out.Sources) > 0 {
		text += "\n\nSources:"
		for _, s := range out.Sources {
			text += "\n- " + strings.TrimSpace(s.Title+" "+s.URL)
		}
	}
	return text
}

// fannedText is the result of a fan for the MCP tools: the winner of a race,
// or every answer under its site and then the sites that failed.
func fannedText[T any](mode string, outs []fanned[T], text func(T) string) string {
	if mode == driver.RouteRace {
		return text(outs[0].out)
	}
	s := sections(outs, text)
	if failed := failures(outs); len(failed) > 0 {
		s += "\n\n[no answer from " + strings.Join(failed, "; ") + "]"
	}
	return s
}

// fanText is fanAsk for the MCP tools: the text, and the sites it is from.
func (x *cli) fanText(ctx context.Context, mode string, sites []string, body map[string]any, sources bool) (text, from string, err error) {
	outs, err := x.fanAsk(ctx, mode, sites, body)
	if err != nil {
		return "", "", err
	}
	var gave []string
	for _, o := range outs {
		if o.err == nil {
			gave = append(gave, o.site)
		}
	}
	return fannedText(mode, outs, func(a apiAnswer) string { return answerText(a, sources) }), strings.Join(gave, ", "), nil
}
