package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"golang.org/x/term"

	"github.com/asdl/agent/internal/uninstall"
)

// uninstall takes the agent off this machine. It works from the files on disk, so neither the agent nor its Hub
// has to be there.
func (e *env) uninstall(args []string) error {
	yes := false
	for _, a := range args {
		if a != "--yes" && a != "-y" {
			return usageError{"expected asdl-agent uninstall [--yes]"}
		}
		yes = true
	}
	if err := needRoot("uninstalling the agent"); err != nil {
		return err
	}
	sys := uninstall.This()
	slug, err := sys.Choose(e.hub)
	if err != nil {
		return err
	}
	plan, err := sys.Plan(slug, nil)
	if err != nil {
		return err
	}
	fmt.Fprintf(e.out, "%s\nA terminal opened from the Hub closes, because its connection goes too.\n\n", plan.Describe())
	if !yes {
		if !term.IsTerminal(int(os.Stdin.Fd())) {
			return errors.New("nothing was removed: there is no terminal to ask on. Add --yes to go ahead")
		}
		if !confirm(os.Stdin, e.out, "Uninstall it? [y/N] ") {
			fmt.Fprintln(e.out, "Nothing was removed.")
			return nil
		}
	}

	// In the Hub's terminal the connection ends halfway; the rest still has to go
	signal.Ignore(syscall.SIGHUP, syscall.SIGPIPE)
	fmt.Fprintln(e.out, "Stopping the agent…")
	say := func(s string) { fmt.Fprintln(e.out, s) }
	if err := errors.Join(plan.StopService(), plan.Remove(say)); err != nil {
		return fmt.Errorf("not everything could be removed:\n%w", err)
	}
	fmt.Fprintf(e.out, "\n%s\n%sIf the node is still in the Hub's dashboard, remove it there too.\n", e.paint(green, "The agent is uninstalled."), plan.Stays())
	return nil
}

// confirm takes only a yes for a yes.
func confirm(in io.Reader, out io.Writer, question string) bool {
	fmt.Fprint(out, question)
	a, _ := bufio.NewReader(in).ReadString('\n')
	a = strings.ToLower(strings.TrimSpace(a))
	return a == "y" || a == "yes"
}
