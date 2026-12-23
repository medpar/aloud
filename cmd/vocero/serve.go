package main

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/api"
	"github.com/medpar/vocero/internal/app"
	"github.com/medpar/vocero/internal/demo"
	"github.com/medpar/vocero/internal/netguard"
	"github.com/medpar/vocero/internal/store"
)

// Only this machine, until someone decides otherwise. The container image
// listens on every address of the container.
const defaultAddr = "127.0.0.1:4180"

type config struct {
	addr, url, data, secret string
}

func fromEnv() config {
	c := config{addr: cmp.Or(os.Getenv("VOCERO_ADDR"), defaultAddr), url: os.Getenv("VOCERO_URL"), data: cmp.Or(os.Getenv("VOCERO_DATA"), "data"), secret: os.Getenv("VOCERO_SECRET")}
	if c.url == "" {
		c.url = "http://localhost" + portOf(c.addr)
	}
	return c
}

func portOf(addr string) string {
	_, port, _ := net.SplitHostPort(addr)
	return ":" + port
}

func open(c config) (*app.App, error) {
	u, err := url.Parse(c.url)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.Trim(u.Path, "/") != "" {
		return nil, fmt.Errorf("VOCERO_URL must be the address people open, such as https://vocero.example.com, and it is %q", c.url)
	}
	db, err := store.Open(c.data, c.secret)
	if err != nil {
		return nil, err
	}
	level := slog.LevelInfo
	if os.Getenv("VOCERO_DEBUG") != "" {
		level = slog.LevelDebug
	}
	a := app.New(db, c.url, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))
	a.Version = version
	netguard.AllowPrivate.Store(os.Getenv("VOCERO_PRIVATE_URLS") != "")
	return a, nil
}

func serve(ctx context.Context) error {
	c := fromEnv()
	a, err := open(c)
	if err != nil {
		return err
	}
	// On the internet, the first visitor could otherwise become the owner.
	if a.Public() && a.Fresh(ctx) {
		a.Setup = store.Secret()
	}
	return listen(ctx, a, c)
}

func listen(ctx context.Context, a *app.App, c config) error {
	defer a.DB.Close()
	if err := a.DB.Own(ctx); err != nil {
		return err
	}
	// Vocero allocates little, so collecting garbage more often costs nothing
	// noticeable and keeps memory low.
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(40)
	}
	l, err := net.Listen("tcp", c.addr)
	if err != nil {
		return fmt.Errorf("cannot listen on %s: %w", c.addr, err)
	}
	// Streams stay open for long, so they end with this context.
	live, hangUp := context.WithCancel(context.Background())
	defer hangUp()
	srv := &http.Server{Handler: api.New(a).Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 32 << 10,
		BaseContext: func(net.Listener) context.Context { return live }, ErrorLog: slog.NewLogLogger(a.Log.Handler(), slog.LevelDebug)}
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(l) }()
	a.Log.Info("Vocero is running", "url", a.URL, "version", version)
	if a.Setup != "" {
		a.Log.Info("open this link to create the first account", "link", a.URL+"/join/"+a.Setup)
	}
	worker, stopWorker := context.WithCancel(ctx)
	defer stopWorker()
	done := make(chan struct{})
	go func() { a.Run(worker); close(done) }()
	select {
	case err = <-failed:
	case <-ctx.Done():
		err = nil
	}
	stopWorker()
	hangUp()
	quit, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(quit)
	<-done
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// tryDemo runs a throwaway server with sample data. Nothing leaves the machine.
func tryDemo(ctx context.Context) error {
	dir, err := os.MkdirTemp("", "vocero-demo-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	c := fromEnv()
	c.data, c.secret = dir, ""
	demo.Simulate()
	a, err := open(c)
	if err != nil {
		return err
	}
	if err := demo.Fill(ctx, a); err != nil {
		return err
	}
	fmt.Printf("\n  Vocero demo: %s\n  Email:       %s\n  Password:    %s\n\n  The networks are simulated and everything is deleted when you stop it.\n\n", a.URL, demo.Email, demo.Password)
	return listen(ctx, a, c)
}

// health lets a container check itself without extra tools.
func health(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1"+portOf(fromEnv().addr)+"/healthz", nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("the server answered %s", res.Status)
	}
	return nil
}

func backup(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return errors.New("say where to write it: vocero backup vocero-backup.db, or - to print it")
	}
	c := fromEnv()
	db, err := store.Open(c.data, c.secret)
	if err != nil {
		return err
	}
	defer db.Close()
	if args[0] == "-" {
		file := filepath.Join(c.data, "backup-"+store.Secret()+".tmp")
		defer os.Remove(file)
		if err := db.Backup(ctx, file); err != nil {
			return err
		}
		f, err := os.Open(file)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(os.Stdout, f)
		return err
	}
	if err := db.Backup(ctx, args[0]); err != nil {
		return err
	}
	fmt.Println("Saved " + args[0])
	if c.secret == "" {
		fmt.Println("Keep a copy of " + filepath.Join(c.data, "secret.key") + " too. Without it the connected accounts in the backup cannot be read.")
	}
	fmt.Println("Images and videos are in " + filepath.Join(c.data, "media") + ".")
	return nil
}

func password(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return errors.New("say whose: vocero password you@example.com")
	}
	fmt.Fprint(os.Stderr, "New password (10 characters or more): ")
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return errors.New("no password was given")
	}
	a, err := open(fromEnv())
	if err != nil {
		return err
	}
	defer a.DB.Close()
	if err := a.ResetPassword(ctx, args[0], strings.TrimRight(line, "\r\n")); err != nil {
		return err
	}
	fmt.Println("Done. They can sign in with it now.")
	return nil
}
