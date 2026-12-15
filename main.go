package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"time"
)

var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, service+":", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	action := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") && !strings.Contains(args[0], "://") {
		action, args = args[0], args[1:]
	}
	var o options
	var forget bool
	fs := flag.NewFlagSet(service, flag.ContinueOnError)
	fs.StringVar(&o.resource, "url", "", "JumpServer HTTPS site or full MCP URL (default path /koko/mcp)")
	fs.StringVar(&o.issuer, "issuer", "", "HTTPS site origin if different from the MCP origin")
	fs.StringVar(&o.caFile, "ca-cert", "", "Additional trusted CA file (PEM)")
	fs.StringVar(&o.pin, "pin-sha256", "", "Trust only this MCP leaf certificate SHA-256 fingerprint (hex)")
	fs.StringVar(&o.issuerPin, "issuer-pin-sha256", "", "Leaf fingerprint for a separate OAuth issuer")
	fs.BoolVar(&o.insecure, "insecure", false, "Skip HTTPS certificate verification for MCP and OAuth (unsafe)")
	fs.BoolVar(&o.insecure, "k", false, "Alias for --insecure")
	fs.BoolVar(&o.noBrowser, "no-browser", false, "Print the login URL instead of launching a browser")
	fs.BoolVar(&forget, "forget-client", false, "Also remove the local client registration on logout")
	fs.DurationVar(&o.timeout, "timeout", 2*time.Minute, "Timeout per MCP request")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: jms-mcp-proxy [serve|check|login|logout] [options] URL")
		fmt.Fprintln(os.Stderr, "Serve is the default. The first connection opens your browser for authorization.")
		fs.PrintDefaults()
	}
	if action == "version" || len(args) == 1 && args[0] == "--version" {
		fmt.Fprintln(os.Stderr, service, version)
		return nil
	}
	// Allow appending TLS options to an existing one-line URL in a GUI.
	if len(args) > 0 && strings.HasPrefix(args[0], "https://") {
		args = append([]string{"--url"}, args...)
	}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}
	if fs.NArg() == 1 && o.resource == "" {
		o.resource = fs.Arg(0)
	} else if fs.NArg() != 0 {
		return fmt.Errorf("specify one JumpServer URL")
	}
	if action == "help" || o.resource == "" {
		fs.Usage()
		if action == "help" {
			return nil
		}
		return fmt.Errorf("a JumpServer URL is required")
	}
	if forget && action != "logout" {
		return fmt.Errorf("--forget-client is only available with logout")
	}
	if o.insecure && action != "login-if-needed" {
		fmt.Fprintln(os.Stderr, "WARNING: --insecure disables HTTPS certificate verification for JumpServer MCP and OAuth. An attacker could intercept tokens and operations.")
	}
	p, err := newProxy(o)
	if err != nil {
		return err
	}
	open := func(link string) error {
		printLink := func() {
			fmt.Fprintln(os.Stderr, "Open this private JumpServer authorization URL in your browser:", link)
		}
		if o.noBrowser {
			printLink()
		} else {
			fmt.Fprintln(os.Stderr, "Complete JumpServer authorization in your browser.")
			go func() {
				if launchBrowser(link) != nil {
					printLink()
				}
			}()
		}
		return nil
	}
	switch action {
	case "check":
		m, err := p.discover(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "Discovery OK. Issuer %s, dynamic registration %t\n", m.Issuer, m.Register != "")
	case "login":
		if err := p.login(ctx, open, true); err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "JumpServer authorization saved in the system keyring.")
	case "login-if-needed":
		return p.login(ctx, open, false)
	case "logout":
		if err := p.logout(ctx, forget); err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "Local JumpServer tokens removed.")
	case "serve":
		return bridge(ctx, p.client(), p.resource, os.Stdin, os.Stdout, func(ctx context.Context, detach bool) error {
			if detach {
				return p.loginInChild(ctx, args)
			}
			return p.login(ctx, open, false)
		})
	default:
		return fmt.Errorf("unknown command %q", action)
	}
	return nil
}

// WorkBuddy and Codex can close a probe while the browser is open. Let the
// login process own the callback and the normal five-minute deadline. It
// rechecks the keyring under the same lock in case another client signed in.
func (p *proxy) loginInChild(ctx context.Context, args []string) error {
	// Keep cached probes local. Only the child attempts token rotation.
	var cached bool
	err := p.withSession(ctx, func(s *session) error {
		cached = s.hasValidAccess()
		return nil
	})
	if err != nil || cached {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, append([]string{"login-if-needed"}, args...)...)
	cmd.SysProcAttr = loginProcessAttrs()
	// Relay login prompts without keeping the MCP client's stderr pipe open.
	cmd.Stderr = io.MultiWriter(os.Stderr)
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-done:
		return err
	}
}

func launchBrowser(link string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", link)
	case "windows":
		cmd = exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", link)
	default:
		cmd = exec.Command("xdg-open", link)
	}
	return cmd.Run()
}
