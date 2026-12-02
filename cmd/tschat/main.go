// Command tschat is a chat over tailcat: a hub server with rooms, a
// terminal client, and one-to-one peer-to-peer chats. No Tailscale account,
// tailnet, or root is needed.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/tailscale/tailcat"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"

	"github.com/jorgemarey/tschat"
	"github.com/jorgemarey/tschat/internal/client"
	"github.com/jorgemarey/tschat/internal/config"
	"github.com/jorgemarey/tschat/internal/files"
	"github.com/jorgemarey/tschat/internal/identity"
	"github.com/jorgemarey/tschat/internal/images"
	"github.com/jorgemarey/tschat/internal/notify"
	"github.com/jorgemarey/tschat/internal/proto"
	"github.com/jorgemarey/tschat/internal/server"
	"github.com/jorgemarey/tschat/internal/tui"
)

const usage = `tschat — chat over tailcat (no account, no tailnet, no root)

Usage:
  tschat serve  [-c config.hcl | quick flags]   run a hub server
  tschat join   <address> -u <user> [-r room]   join a hub (TUI)
  tschat p2p    -u <user> [--peer nodekey:...]  host a one-to-one chat
  tschat p2p    <address> -u <user>             join a one-to-one chat
  tschat id     [--key path]                    print your public key
  tschat genkey <path>                          create a server key (stable address)
  tschat version                                print the version

Run "tschat <command> -h" for the flags of each command.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	var err error
	switch cmd {
	case "serve":
		err = cmdServe(args)
	case "join":
		err = cmdJoin(args)
	case "p2p":
		err = cmdP2P(args)
	case "id":
		err = cmdID(args)
	case "genkey":
		err = cmdGenkey(args)
	case "version", "-v", "--version", "-version":
		fmt.Println(tschat.Full())
		return
	case "help", "-h", "--help":
		fmt.Print(usage)
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(2)
		}
		fmt.Fprintln(os.Stderr, "tschat:", err)
		os.Exit(1)
	}
}

// parseArgs parses flags that may appear before or after positional
// arguments, returning the positional arguments.
func parseArgs(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		if args[0] == "--" {
			return append(pos, args[1:]...), nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func tailcatLogf(verbose bool) logger.Logf {
	if verbose {
		return log.Printf
	}
	return logger.Discard
}

// --- serve ---

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	cfgPath := fs.String("c", "", "HCL config file (rooms, users, storage)")
	verbose := fs.Bool("verbose", false, "log tailcat internals")
	debug := fs.Bool("debug", false, "debug-level logging")
	// Quick mode: a single room configured from flags.
	room := fs.String("room", "general", "quick mode: room name")
	access := fs.String("access", config.AccessOpen, "quick mode: open | invite")
	storage := fs.String("storage", config.BackendNone, "quick mode: none (stateless) | bolt | sqlite")
	dbPath := fs.String("db", "", "quick mode: database path (bolt/sqlite)")
	maxMsgs := fs.Int("max-messages", 0, "quick mode: messages kept per room (0 = unlimited)")
	maxSize := fs.Int("max-message-size", config.DefaultMaxMessageSize, "quick mode: max message size in bytes")
	keyFile := fs.String("key-file", "", "quick mode: server key file for a stable address")
	port := fs.Int("port", config.DefaultPort, "quick mode: tailcat port")
	var allow multiFlag
	fs.Var(&allow, "allow", "quick mode, invite access: name=nodekey:... (repeatable)")
	var att attachmentFlags
	fs.BoolVar(&att.disabled, "no-attachments", false, "quick mode: disable file attachments")
	fs.StringVar(&att.maxSize, "max-attachment-size", "25MB", "quick mode: largest attachment")
	fs.StringVar(&att.memoryLimit, "memory-limit", "100MB", "quick mode: total attachment bytes kept in memory (ephemeral rooms)")
	fs.StringVar(&att.dir, "files-dir", "", `quick mode: attachment directory for persistent storage (default "<db dir>/files")`)
	if _, err := parseArgs(fs, args); err != nil {
		return err
	}

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	logg := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	var cfg *config.Config
	var reload chan *config.Config
	if *cfgPath != "" {
		var quick []string
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "c", "verbose", "debug":
			default:
				quick = append(quick, "-"+f.Name)
			}
		})
		if len(quick) > 0 {
			return fmt.Errorf("%s cannot be combined with -c; put them in the config file", strings.Join(quick, ", "))
		}
		var err error
		if cfg, err = config.Load(*cfgPath); err != nil {
			return err
		}
		reload = make(chan *config.Config, 1)
		hup := make(chan os.Signal, 1)
		signal.Notify(hup, syscall.SIGHUP)
		go func() {
			for range hup {
				nc, err := config.Load(*cfgPath)
				if err != nil {
					logg.Error("config reload: keeping old config", "err", err)
					continue
				}
				reload <- nc
			}
		}()
	} else {
		var err error
		if cfg, err = quickConfig(*room, *access, *storage, *dbPath, *maxMsgs, *maxSize, *keyFile, *port, allow, att); err != nil {
			return err
		}
	}

	if !*verbose {
		log.SetOutput(io.Discard) // tailscale packages log via the std logger
	}
	ctx, cancel := signalContext()
	defer cancel()
	startAttrs := []any{"version", tschat.HumanVersion(), "protocol", proto.Version}
	if c := tschat.Commit(); c != "" {
		startAttrs = append(startAttrs, "commit", c)
	}
	logg.Info("starting", startAttrs...)
	return server.Run(ctx, server.Options{
		Config:      cfg,
		Log:         logg,
		TailcatLogf: tailcatLogf(*verbose),
		Reload:      reload,
		OnReady: func(addr tailcat.Addr) {
			fmt.Fprintf(os.Stderr, "\ntschat hub ready. Join with:\n\n  tschat join %s -u <name>\n\n", addr)
			fmt.Println(addr)
		},
	})
}

type attachmentFlags struct {
	disabled             bool
	maxSize, memoryLimit string
	dir                  string
}

func quickConfig(room, access, storage, dbPath string, maxMsgs, maxSize int, keyFile string, port int, allow []string, att attachmentFlags) (*config.Config, error) {
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("port %d out of range", port)
	}
	maxAtt, err := files.ParseSize(att.maxSize)
	if err != nil {
		return nil, fmt.Errorf("-max-attachment-size: %w", err)
	}
	memLimit, err := files.ParseSize(att.memoryLimit)
	if err != nil {
		return nil, fmt.Errorf("-memory-limit: %w", err)
	}
	cfg := &config.Config{
		Server: config.Server{
			KeyFile:           keyFile,
			Port:              uint16(port),
			MaxMessageSize:    maxSize,
			HistoryOnJoin:     config.DefaultHistoryOnJoin,
			MessagesPerSecond: config.DefaultMessagesPerSecond,
			Burst:             config.DefaultBurst,
			ShowActiveRoom:    true,
			Storage:           config.Storage{Type: storage, Path: dbPath},
			Attachments: config.Attachments{
				Enabled:     !att.disabled,
				MaxSize:     maxAtt,
				MemoryLimit: memLimit,
				Dir:         att.dir,
			},
		},
		Users: map[string]key.NodePublic{},
		Rooms: map[string]*config.Room{},
	}
	r := &config.Room{
		Name:           room,
		Storage:        config.StorageEphemeral,
		MaxMessages:    maxMsgs,
		MaxMessageSize: maxSize,
		Access:         access,
		Attachments:    !att.disabled,
		MaxAttachment:  maxAtt,
	}
	if storage != config.BackendNone {
		r.Storage = config.StoragePersistent
	}
	for _, a := range allow {
		name, ks, ok := strings.Cut(a, "=")
		if !ok {
			return nil, fmt.Errorf("-allow %q: want name=nodekey:...", a)
		}
		k, err := identity.ParsePublic(ks)
		if err != nil {
			return nil, fmt.Errorf("-allow %q: %v", a, err)
		}
		cfg.Users[name] = k
		r.Members = append(r.Members, name)
	}
	if access == config.AccessOpen && len(allow) > 0 {
		// In an open room the allow list just reserves the names.
		r.Members = nil
	}
	cfg.Rooms[room] = r
	return cfg, cfg.Validate()
}

// --- client side ---

type clientFlags struct {
	user          *string
	port          *int
	keyPath       *string
	logPath       *string
	verbose       *bool
	mouse         *bool
	notify        *string
	notifyPreview *bool
	notifyWhen    *string
	downloadDir   *string
	maxAttachment *string
	images        *string
	links         *string
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func addClientFlags(fs *flag.FlagSet) *clientFlags {
	return &clientFlags{
		user:          fs.String("u", os.Getenv("TSCHAT_USER"), "username (default $TSCHAT_USER)"),
		port:          fs.Int("port", config.DefaultPort, "tailcat port"),
		keyPath:       fs.String("key", "", "identity key file (default ~/.config/tschat/identity.json)"),
		logPath:       fs.String("log", "", "write debug logs to this file"),
		verbose:       fs.Bool("verbose", false, "include tailcat internals in the log file"),
		mouse:         fs.Bool("mouse", false, "capture the mouse for wheel scrolling (disables normal text selection; toggle with /mouse)"),
		notify:        fs.String("notify", envOr("TSCHAT_NOTIFY", notify.ModeAuto), "desktop notifications: "+strings.Join(notify.Modes, " | ")+" (default $TSCHAT_NOTIFY or auto; toggle with /notify)"),
		notifyPreview: fs.Bool("notify-preview", false, "include the message text in notifications"),
		notifyWhen:    fs.String("notify-when", "unfocused", "notify when the terminal is: unfocused | always"),
		downloadDir:   fs.String("download-dir", envOr("TSCHAT_DOWNLOAD_DIR", defaultDownloadDir()), "where /get saves files (default $TSCHAT_DOWNLOAD_DIR or ~/Downloads/tschat)"),
		maxAttachment: fs.String("max-attachment-size", "25MB", "largest file to receive (and to send in p2p)"),
		images:        fs.String("images", envOr("TSCHAT_IMAGES", "auto"), "show images with /view: auto (ask the terminal) | kitty | off (default $TSCHAT_IMAGES or auto)"),
		links:         fs.String("links", envOr("TSCHAT_LINKS", "on"), "make URLs clickable with OSC 8 hyperlinks: on | off (default $TSCHAT_LINKS or on)"),
	}
}

func defaultDownloadDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "tschat-downloads"
	}
	return filepath.Join(home, "Downloads", "tschat")
}

// tuiOptions builds the TUI options shared by join and p2p.
func (cf *clientFlags) tuiOptions(mode tui.Mode) (tui.Options, error) {
	o := tui.Options{
		Mode:          mode,
		User:          *cf.user,
		Mouse:         *cf.mouse,
		DownloadDir:   *cf.downloadDir,
		NotifyPreview: *cf.notifyPreview,
	}
	switch *cf.notifyWhen {
	case "unfocused":
	case "always":
		o.NotifyAlways = true
	default:
		return o, fmt.Errorf("-notify-when %q: want unfocused or always", *cf.notifyWhen)
	}
	notifyMode := *cf.notify
	if notifyMode == notify.ModeOff {
		// Start with notifications off; /notify on uses the detected kind.
		notifyMode, o.NotifyOff = notify.ModeAuto, true
	}
	var err error
	if o.Notifier, err = notify.New(notifyMode, os.Stdout, nil); err != nil {
		return o, err
	}
	if o.MaxAttachment, err = files.ParseSize(*cf.maxAttachment); err != nil {
		return o, fmt.Errorf("-max-attachment-size: %w", err)
	}
	if o.DownloadDir, err = filepath.Abs(o.DownloadDir); err != nil {
		return o, err
	}
	switch *cf.images {
	case "auto":
		o.Images = images.DetectKitty(500 * time.Millisecond)
	case "kitty":
		o.Images = true
	case "off":
	default:
		return o, fmt.Errorf("-images %q: want auto, kitty or off", *cf.images)
	}
	switch *cf.links {
	case "on":
		o.Links = true
	case "off":
	default:
		return o, fmt.Errorf("-links %q: want on or off", *cf.links)
	}
	return o, nil
}

// setup validates the common flags, loads the identity key and redirects
// logging away from the terminal.
func (cf *clientFlags) setup() (k key.NodePrivate, logf logger.Logf, cleanup func(), err error) {
	if *cf.user == "" {
		return k, nil, nil, errors.New("a username is required: -u <name>")
	}
	if *cf.port < 1 || *cf.port > 65535 {
		return k, nil, nil, fmt.Errorf("port %d out of range", *cf.port)
	}
	if k, err = loadClientKey(*cf.keyPath, true); err != nil {
		return k, nil, nil, err
	}
	logf = logger.Discard
	cleanup = func() {}
	log.SetOutput(io.Discard)
	if *cf.logPath != "" {
		f, err := os.OpenFile(*cf.logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return k, nil, nil, err
		}
		log.SetOutput(f)
		if *cf.verbose {
			logf = log.Printf
		}
		cleanup = func() { f.Close() }
	}
	return k, logf, cleanup, nil
}

func loadClientKey(path string, announce bool) (key.NodePrivate, error) {
	if path == "" {
		var err error
		if path, err = identity.DefaultClientKeyPath(); err != nil {
			return key.NodePrivate{}, err
		}
	}
	k, created, err := identity.LoadOrCreateClient(path)
	if err != nil {
		return k, err
	}
	if created && announce {
		fmt.Fprintf(os.Stderr, "created new identity %s\n  public key: %s\n", path, k.Public())
	}
	return k, nil
}

func cmdJoin(args []string) error {
	fs := flag.NewFlagSet("join", flag.ContinueOnError)
	cf := addClientFlags(fs)
	room := fs.String("r", "", "room to open first (default: the first room you can access)")
	reconnectMax := fs.String("reconnect-max", envOr("TSCHAT_RECONNECT_MAX", "5m"), "when the connection drops, retry with growing waits up to this long (e.g. 30s, 5m); off disables reconnecting (default $TSCHAT_RECONNECT_MAX or 5m)")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: tschat join <address> -u <user> [-r room]")
	}
	addr := parseAddrArg(pos[0])
	if _, err := tailcat.ParseAddr(addr); err != nil {
		return fmt.Errorf("invalid address: %w", err)
	}
	opts, err := cf.tuiOptions(tui.ModeHub)
	if err != nil {
		return err
	}
	if opts.ReconnectMax, err = parseReconnectMax(*reconnectMax); err != nil {
		return err
	}
	k, logf, cleanup, err := cf.setup()
	if err != nil {
		return err
	}
	defer cleanup()
	port := uint16(*cf.port)
	opts.Room = strings.TrimPrefix(*room, "#")
	opts.Connect = func(ctx context.Context, report func(tui.Status)) (tui.Session, error) {
		report(tui.Status{Text: "connecting to hub over tailcat…"})
		ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		c, err := client.Dial(ctx, addr, port, k, logf)
		return tui.Session{Conn: c}, err
	}
	return tui.Run(opts)
}

// parseReconnectMax parses --reconnect-max: a duration of at least one
// second, or off (0: don't reconnect).
func parseReconnectMax(s string) (time.Duration, error) {
	switch s {
	case "off", "0":
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < time.Second {
		return 0, fmt.Errorf("-reconnect-max %q: want a duration of at least 1s (e.g. 30s, 5m) or off", s)
	}
	return d, nil
}

func cmdP2P(args []string) error {
	fs := flag.NewFlagSet("p2p", flag.ContinueOnError)
	cf := addClientFlags(fs)
	peerStr := fs.String("peer", "", "host: only admit this key (nodekey:...); default: the first to connect")
	maxSize := fs.Int("max-message-size", config.DefaultMaxMessageSize, "max message size in bytes")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return errors.New("usage: tschat p2p [address] -u <user>")
	}
	var peer key.NodePublic
	if *peerStr != "" {
		if len(pos) == 1 {
			return errors.New("-peer only applies when hosting")
		}
		if peer, err = identity.ParsePublic(*peerStr); err != nil {
			return fmt.Errorf("-peer: %w", err)
		}
	}
	opts, err := cf.tuiOptions(tui.ModeP2P)
	if err != nil {
		return err
	}
	k, logf, cleanup, err := cf.setup()
	if err != nil {
		return err
	}
	defer cleanup()
	port := uint16(*cf.port)

	var connect tui.ConnectFunc
	if len(pos) == 1 {
		addr := parseAddrArg(pos[0])
		if _, err := tailcat.ParseAddr(addr); err != nil {
			return fmt.Errorf("invalid address: %w", err)
		}
		connect = func(ctx context.Context, report func(tui.Status)) (tui.Session, error) {
			report(tui.Status{Text: "connecting to peer over tailcat…"})
			ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
			defer cancel()
			c, err := client.Dial(ctx, addr, port, k, logf)
			if errors.Is(err, client.ErrDialTimeout) {
				err = errors.New("timed out: the host may have quit, or someone else already joined this chat")
			}
			return tui.Session{Conn: c}, err
		}
	} else {
		connect = func(ctx context.Context, report func(tui.Status)) (tui.Session, error) {
			report(tui.Status{Text: "starting tailcat node…"})
			h, err := client.NewHost(ctx, port, peer, logf)
			if err != nil {
				return tui.Session{}, err
			}
			text := "waiting for your peer to connect…"
			if !peer.IsZero() {
				text = "waiting for " + peer.ShortString() + " to connect…"
			}
			report(tui.Status{Text: text, Addr: fmt.Sprintf("tschat p2p %s -u <name>", h.Addr())})
			c, err := h.Accept(ctx)
			if err != nil {
				h.Close()
				return tui.Session{}, err
			}
			return tui.Session{Conn: c, Host: h}, nil
		}
	}
	opts.Connect = connect
	opts.MaxMessageSize = *maxSize
	return tui.Run(opts)
}

// parseAddrArg normalizes a pasted address: terminals often insert line
// breaks or spaces when copying a wrapped address.
func parseAddrArg(s string) tailcat.Addr {
	return tailcat.Addr(strings.Join(strings.Fields(s), ""))
}

// --- keys ---

func cmdID(args []string) error {
	fs := flag.NewFlagSet("id", flag.ContinueOnError)
	keyPath := fs.String("key", "", "identity key file (default ~/.config/tschat/identity.json)")
	if _, err := parseArgs(fs, args); err != nil {
		return err
	}
	k, err := loadClientKey(*keyPath, false)
	if err != nil {
		return err
	}
	fmt.Println(k.Public())
	return nil
}

func cmdGenkey(args []string) error {
	fs := flag.NewFlagSet("genkey", flag.ContinueOnError)
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: tschat genkey <path>")
	}
	log.SetOutput(io.Discard)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pk, err := identity.NewServerKey(ctx)
	if err != nil {
		return err
	}
	if err := identity.Save(pos[0], pk); err != nil {
		return err
	}
	setup, err := identity.PrepareServer(ctx, pk)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "wrote %s (DERP region %d, %s)\nserver address:\n", pos[0], setup.Region.RegionID, setup.Region.RegionName)
	fmt.Println(setup.Addr)
	return nil
}
