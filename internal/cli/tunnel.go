package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/asdl/agent/internal/enrollment"
	"github.com/asdl/agent/internal/mesh"
	"github.com/asdl/agent/internal/monitor"
)

// tunnel is `asdl-agent tunnel`; its service runs `tunnel run <config>`.
func (e *env) tunnel(args []string) error {
	if len(args) == 2 && args[0] == "run" {
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		return mesh.Run(ctx, args[1])
	}
	if len(args) > 0 {
		return usageError{"it takes nothing, or: run <config file>"}
	}
	a, err := e.findAgent()
	if err != nil {
		return err
	}
	vpnIP := str(a.status["vpn_ip"])
	st, err := mesh.Status(vpnIP)
	if err != nil {
		if os.Geteuid() != 0 {
			return fmt.Errorf("%w (try it with sudo)", err)
		}
		return err
	}
	shake := "never: the Hub hasn't answered yet"
	if !st.Handshake.IsZero() {
		shake = ago(st.Handshake)
	}
	fmt.Fprintf(e.out, "Interface:       %s\nAddress:         %s\nHub:             %s\nLast handshake:  %s\nReceived / sent: %.1f / %.1f MB\n",
		st.Interface, vpnIP, orNone(st.Endpoint), shake, float64(st.Received)/1e6, float64(st.Sent)/1e6)
	return nil
}

// enroll is for the installer: it prints shell assignments. The token comes on standard input, where other
// users of the machine can't see it.
func (e *env) enroll(args []string) error {
	fs := flag.NewFlagSet("enroll", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	hub, host, user := fs.String("hub-url", "", ""), fs.String("hostname", "", ""), fs.String("ssh-user", "", "")
	if err := fs.Parse(args); err != nil || *hub == "" || *host == "" {
		return usageError{"add a machine with the command under Settings → Node enrollment on the Hub"}
	}
	token, err := io.ReadAll(io.LimitReader(os.Stdin, 4096))
	if err != nil {
		return err
	}
	info, err := monitor.NewMonitor("").GetSystemInfo()
	if err != nil {
		return err
	}
	vars, err := enrollment.Enroll(*hub, strings.TrimSpace(string(token)), *host, *user, info)
	if err != nil {
		return err
	}
	fmt.Fprint(e.out, vars)
	return nil
}
