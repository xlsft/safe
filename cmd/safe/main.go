// Command safe manages independent snapshot histories.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"unicode/utf8"

	"filippo.io/age"

	"github.com/xlsft/safe"
	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/secret"
	"github.com/xlsft/safe/internal/share"
	"github.com/xlsft/safe/internal/sources/server"
	"github.com/xlsft/safe/internal/state"
)

var version = "dev"

const help = `safe COMMAND [arguments]

  Use -c PATH for commands that read safe.yaml and --network NAME for client requests.
  Flags can precede or follow arguments. After -- all arguments are positional.

  network create NAME          create a network on a running listener
  network identity             show this running node's public ID
  network invite NODE --id ID  issue a device-bound invitation
  network join [URL]           join from this running node using stdin
  network admin                issue a new local administrator invitation
  network ls | network use NAME  list or select a local client profile
  login [URL]                  activate a user invitation from stdin
  nodes | members | status [NODE/SOURCE]  inspect the selected network
  user invite NAME --on NODE/SOURCE --allow status,run [--ttl 15m --access 30d]
  network revoke DEVICE_ID     revoke a device and its sessions
  download NODE/SOURCE@TAG --all --into FILE  save a private tar archive
  prune --remote RECEIVER      preview store maintenance through a receiver

  gateway --socket PATH         dedicated download frontend behind HTTPS
  share SOURCE@TAG --all        prepare a link (--path /dir for a subtree, --ttl 15m)
  shares | revoke ID            list or revoke local grants
  serve                         run scheduler and reload on SIGHUP
  validate                      compile YAML offline
  init STORE                    create a new encrypted repository
  plan SOURCE                   check source and repository settings
  run SOURCE                    capture a snapshot
  snapshots STORE | holds STORE list published or quarantined snapshots
  approve SOURCE ID             publish a reviewed candidate
  reject SOURCE ID              reject a candidate
  restore STORE ID --into PATH  restore to a fresh directory or s3://bucket/prefix/
  recover STORE [ID]            use a recovery descriptor to list or restore
  verify STORE [--full]         check the next partition or all data
  prune STORE                   preview retirement (--apply --maintenance-file FILE)
  cleanup SOURCE                retry pending after hook with --allow-hooks
  recovery-confirm STORE        confirm a legacy recipient from the recovery machine
  recovery-export               publish an encrypted recovery bundle
  keygen --out FILE             create a private age identity, print its public recipient
  keychain init|list|put [KEY]  manage encrypted secrets (values from stdin)
  read                          SSH source protocol on stdin/stdout
  version                       print version
`

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if e := run(ctx, os.Args[1:], os.Stdout); e != nil {
		fmt.Fprintln(os.Stderr, "safe:", e)
		os.Exit(1)
	}
}
func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		args = []string{"help"}
	}
	command := args[0]
	args = args[1:]
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	// The shared flag set includes options for other commands.
	fs.SetOutput(io.Discard)
	path := fs.String("c", "safe.yaml", "YAML path")
	into := fs.String("into", "", "empty destination")
	outFile := fs.String("out", "", "new identity path")
	allow := fs.Bool("allow-hooks", false, "permit hooks in trusted configuration")
	apply := fs.Bool("apply", false, "apply a retention plan")
	full := fs.Bool("full", false, "read all referenced data")
	maint := fs.String("maintenance-file", "", "separate S3 maintenance credential file")
	ttl := fs.String("ttl", "", "duration within policy")
	subtree := fs.String("path", "", "archive subtree")
	all := fs.Bool("all", false, "explicitly approve whole snapshot")
	socket := fs.String("socket", "/var/lib/safe/gateway/safe.sock", "download socket")
	listen := fs.String("listen", "127.0.0.1:8080", "gateway listener")
	bundle := fs.String("bundle", "", "trusted recovery generation digest")
	var nf netFlags
	fs.StringVar(&nf.on, "on", "", "resource scope")
	fs.StringVar(&nf.allow, "allow", "", "comma-separated permissions")
	fs.StringVar(&nf.device, "id", "", "node fingerprint")
	fs.StringVar(&nf.pin, "pin", "", "expected parent device fingerprint")
	fs.StringVar(&nf.profile, "network", "", "network profile")
	fs.StringVar(&nf.access, "access", "30d", "membership lifetime")
	fs.BoolVar(&nf.remote, "remote", false, "use selected network")
	pos, flags, e := parseArgs(fs, args)
	if errors.Is(e, flag.ErrHelp) {
		_, e = fmt.Fprint(out, help)
		return e
	}
	if e != nil {
		return e
	}
	arg := func(i int) string {
		if i < len(pos) {
			return pos[i]
		}
		return ""
	}
	print := func(v any, e error) error {
		if e != nil {
			return e
		}
		return json.NewEncoder(out).Encode(v)
	}
	network := nf.handles(command, arg(0))
	if e := checkArgs(command, pos, flags, network); e != nil {
		return e
	}
	switch command {
	case "help", "--help":
		_, e := fmt.Fprint(out, help)
		return e
	case "read":
		return server.Read(ctx, os.Stdin, out)
	case "version":
		_, e := fmt.Fprintln(out, version)
		return e
	case "download", "share":
		if *all == (*subtree != "") {
			return errors.New("choose either --all or --path")
		}
		// Both protocols use JSON strings, which replace invalid bytes with U+FFFD.
		if !utf8.ValidString(*subtree) {
			return errors.New("--path must be valid UTF-8")
		}
		if command == "download" && *into == "" {
			return errors.New("download requires --into FILE")
		}
	case "prune":
		if *maint != "" && !*apply {
			return errors.New("--maintenance-file requires --apply")
		}
	case "recover":
		if *bundle != "" && len(pos) != 1 {
			return errors.New("supply one trusted recovery bundle and no snapshot ID")
		}
		if *bundle == "" && len(pos) == 1 && *into != "" {
			return errors.New("recover --into requires a snapshot ID or --bundle")
		}
		if (*bundle != "" || len(pos) == 2) && *into == "" {
			return errors.New("--into is required")
		}
	case "restore":
		if !network && *into == "" {
			return errors.New("--into is required")
		}
	}
	if network {
		return nf.execute(ctx, out, command, arg, *path, *ttl, *subtree, *into, *all, *apply)
	}
	if command == "keygen" {
		if *outFile == "" {
			return errors.New("--out is required")
		}
		id, e := age.GenerateX25519Identity()
		if e != nil {
			return e
		}
		if e = secret.Atomic(*outFile, []byte(id.String()+"\n"), true); e != nil {
			return e
		}
		_, e = fmt.Fprintln(out, id.Recipient())
		return e
	}
	if command == "gateway" {
		return gateway(ctx, *socket, *listen)
	}
	load := config.Load
	switch command {
	case "recovery-confirm", "recover", "restore", "snapshots", "verify", "keychain", "init":
		load = config.LoadRecovery
	}
	c, e := load(*path)
	if e != nil {
		return e
	}
	if command == "share" || command == "shares" || command == "revoke" {
		return manage(ctx, out, c.Runtime.State, share.Request{Action: command, Ref: arg(0), ID: arg(0), TTL: *ttl, Path: *subtree, All: *all})
	}
	if command == "validate" {
		return print(map[string]int{"sources": len(c.Sources), "stores": len(c.Stores)}, nil)
	}
	if command == "keychain" {
		ch := secret.From(c)
		unlock, e := state.Lock(c.Runtime.State, "keychain", true)
		if e != nil {
			return e
		}
		defer unlock()
		switch arg(0) {
		case "init":
			return ch.Init()
		case "list":
			m, e := ch.Entries()
			if e != nil {
				return e
			}
			names := []string{}
			for k := range m {
				names = append(names, k)
			}
			sort.Strings(names)
			return print(names, nil)
		case "put":
			if !regexp.MustCompile("^[a-z][a-z0-9_]{0,62}$").MatchString(arg(1)) {
				return errors.New("invalid entry name")
			}
			b, e := secret.Read(os.Stdin, 1<<20)
			if e != nil {
				return e
			}
			return ch.Put(arg(1), b)
		}
		return errors.New("expected init, list or put")
	}
	// Read-only commands never run configured hooks.
	execHooks := command == "serve" || command == "run" || command == "cleanup"
	app, e := safe.Open(ctx, c, safe.Options{AllowHooks: *allow || !execHooks})
	if e != nil {
		return e
	}
	defer app.Close()
	switch command {
	case "init":
		return app.Init(ctx, arg(0))
	case "serve":
		logger, e := serveLogger(c)
		if e != nil {
			return e
		}
		slog.SetDefault(logger)
		ctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		defer func() { cancel(); <-done }()
		reload := make(chan os.Signal, 1)
		signal.Notify(reload, syscall.SIGHUP)
		defer signal.Stop(reload)
		go func() {
			defer close(done)
			for {
				select {
				case <-ctx.Done():
					return
				case <-reload:
					next, e := config.Load(*path)
					var nextLogger *slog.Logger
					if e == nil {
						nextLogger, e = serveLogger(next)
					}
					if e == nil {
						e = app.Reload(ctx, next)
					}
					if e != nil {
						slog.Error("reload rejected")
					} else {
						slog.SetDefault(nextLogger)
						slog.Info("plan reloaded")
					}
				}
			}
		}()
		return safe.Serve(ctx, app)
	case "recovery-confirm":
		return print(app.ConfirmRecovery(ctx, arg(0)))
	case "recovery-export":
		return print(app.ExportRecovery(ctx))
	case "plan":
		return print(app.Plan(ctx, arg(0)))
	case "run":
		s, e := app.Run(ctx, arg(0))
		if errors.Is(e, safe.ErrHeld) {
			_ = print(s, nil)
		}
		return print(s, e)
	case "holds", "snapshots":
		return print(app.Snapshots(ctx, arg(0), command == "holds"))
	case "approve", "reject":
		return app.Review(ctx, arg(0), arg(1), command == "approve")
	case "cleanup":
		return app.Cleanup(ctx, arg(0))
	case "restore", "recover":
		if command == "recover" {
			if *bundle != "" {
				digest := *bundle
				if strings.HasPrefix(digest, "v1/recovery/") && strings.HasSuffix(digest, ".age") {
					digest = strings.TrimSuffix(strings.TrimPrefix(digest, "v1/recovery/"), ".age")
				}
				return app.RecoverBundle(ctx, arg(0), digest, *into)
			}
			if len(pos) == 1 {
				return print(app.Snapshots(ctx, arg(0), false))
			}
		}
		return app.Restore(ctx, arg(0), arg(1), *into)
	case "prune":
		var cred config.Secret
		cred.File = *maint
		return print(app.Prune(ctx, arg(0), cred, *apply))
	case "verify":
		return app.Verify(ctx, arg(0), *full)
	default:
		return errors.New("unknown command, run safe help")
	}
}

func serveLogger(c *config.Config) (*slog.Logger, error) {
	var level slog.Level
	if e := level.UnmarshalText([]byte(c.Runtime.Log.Level)); e != nil {
		return nil, e
	}
	opt := &slog.HandlerOptions{Level: level}
	if c.Runtime.Log.Format == "text" {
		return slog.New(slog.NewTextHandler(os.Stderr, opt)), nil
	}
	return slog.New(slog.NewJSONHandler(os.Stderr, opt)), nil
}
