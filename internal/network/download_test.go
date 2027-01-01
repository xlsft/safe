package network

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/engine"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/sources/server"
	"github.com/xlsft/safe/internal/state"
)

func TestPausedNetworkReadReleasesPin(t *testing.T) {
	vault, node, _, _ := commandPair(t)
	data := bytes.Repeat([]byte("safe"), 64<<10)
	offer := engine.Offer{
		Source: "system", Target: "backup", Kind: "server",
		Run: repo.Nonce(), Selection: repo.Nonce(),
	}
	_, err := node.Forward(t.Context(), offer, func(add server.Sink) error {
		entry := repo.Entry{Path: []byte("file"), Kind: "file", Size: int64(len(data))}
		return add(entry, bytes.NewReader(data))
	})
	must(t, err)

	for _, mode := range []string{"complete", "cancel", "revoke"} {
		t.Run(mode, func(t *testing.T) {
			q := Request{Action: "read", Source: "web/system", Selector: "latest", All: true}
			id := NewIdentity()
			must(t, vault.update(func(d *registry) error {
				d.Members[id.ID()] = Member{
					Name: "reader", Role: "user", On: q.Source,
					Allow: []string{"read"}, Until: time.Now().Add(time.Hour),
				}
				return nil
			}))
			reader, err := Connect(node.Profile, id)
			must(t, err)
			defer reader.http.CloseIdleConnections()
			// The archive exceeds the stream window, so the server must wait for reads.
			reader.http.Transport.(*http.Transport).HTTP2 = &http.HTTP2Config{
				MaxReceiveBufferPerStream: 64 << 10,
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			res, err := reader.request(ctx, q, nil)
			must(t, err)
			defer res.Body.Close()
			if res.ProtoMajor != 2 || res.StatusCode != 200 || res.ContentLength <= int64(len(data)) {
				t.Fatalf("expected HTTP/2 archive, got %s %s (%d bytes)",
					res.Proto, res.Status, res.ContentLength)
			}
			prune := func() error {
				_, err := vault.app.Prune(t.Context(), "archive", config.Secret{}, false)
				return err
			}
			if err := prune(); !errors.Is(err, state.ErrBusy) {
				t.Fatalf("expected pin while paused, got %v", err)
			}
			switch mode {
			case "complete":
				_, err := io.CopyN(io.Discard, res.Body, res.ContentLength)
				must(t, err)
			case "cancel":
				cancel()
			case "revoke":
				must(t, vault.revoke("", id.ID()))
			}
			// Keep the response open until maintenance can acquire the exclusive lock.
			deadline := time.Now().Add(2 * time.Second)
			err = prune()
			for errors.Is(err, state.ErrBusy) && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
				err = prune()
			}
			must(t, err)
			if mode != "complete" {
				_, err := io.CopyN(io.Discard, res.Body, res.ContentLength)
				reject(t, err)
			}
		})
	}
}
