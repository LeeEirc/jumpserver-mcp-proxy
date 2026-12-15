package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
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
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		action, args = args[0], args[1:]
	}
	var o options
	var forget bool
	fs := flag.NewFlagSet(service, flag.ContinueOnError)
	fs.StringVar(&o.resource, "url", "", "Exact JumpServer HTTPS MCP URL")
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
		fmt.Fprintln(os.Stderr, "Usage: jms-mcp-proxy [login|serve|check|logout] --url URL [options]")
		fmt.Fprintln(os.Stderr, "Run login once, then configure the same options for stdio (serve is the default).")
		fs.PrintDefaults()
	}
	if action == "version" || len(args) == 1 && args[0] == "--version" {
		fmt.Fprintln(os.Stderr, service, version)
		return nil
	}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 || action == "help" || o.resource == "" {
		fs.Usage()
		if action == "help" {
			return nil
		}
		return fmt.Errorf("expected --url and named options only")
	}
	if forget && action != "logout" {
		return fmt.Errorf("--forget-client is only available with logout")
	}
	if o.insecure {
		fmt.Fprintln(os.Stderr, "WARNING: --insecure disables HTTPS certificate verification for JumpServer MCP and OAuth. An attacker could intercept tokens and operations.")
	}
	p, err := newProxy(o)
	if err != nil {
		return err
	}
	switch action {
	case "check":
		m, err := p.discover(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "Discovery OK. Issuer %s, dynamic registration %t\n", m.Issuer, m.Register != "")
	case "login":
		loginCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		err := p.login(loginCtx, func(link string) error {
			fmt.Fprintln(os.Stderr, "Complete JumpServer authorization in your browser. Keep this URL private:", link)
			if !o.noBrowser {
				if err := launchBrowser(link); err != nil {
					fmt.Fprintln(os.Stderr, "Open the URL above manually.")
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "JumpServer authorization saved in the system keyring.")
	case "logout":
		if err := p.logout(ctx, forget); err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "Local JumpServer tokens removed.")
	case "serve":
		if _, err := p.accessToken(ctx); err != nil {
			return err
		}
		return bridge(ctx, p.client(), p.resource, os.Stdin, os.Stdout)
	default:
		return fmt.Errorf("unknown command %q", action)
	}
	return nil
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
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
