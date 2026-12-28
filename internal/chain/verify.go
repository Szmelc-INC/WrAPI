package chain

import (
	"fmt"

	"wrapi/internal/functions"
)

// Verify checks a request against its chain before it runs: the inputs, and
// what the chain and its functions need.
func Verify(l *Library, fns *functions.Library, c *Chain, rec Record) error {
	if _, err := newFrame(c, rec.Inputs); err != nil {
		return err
	}
	dir, write, _ := l.Needs(c)
	switch {
	case dir && rec.Dir == "":
		return fmt.Errorf("%s works on a directory: say which (-C DIR)", c.Name)
	case write && !rec.Write:
		return fmt.Errorf("%s saves files: allow it (-write)", c.Name)
	}
	return l.checkFunctions(c, fns, rec)
}
