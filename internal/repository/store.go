// Package repository implements the Safe v1 encrypted object layout.
package repository

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"filippo.io/age"
	"github.com/tink-crypto/tink-go/v2/aead/subtle"
	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/secret"
)

var ErrUnconfirmed = errors.New("publication unconfirmed")
var ErrMissing = errors.New("object missing")
var ErrExists = errors.New("object exists")
var ErrCorrupt = errors.New("repository integrity check failed")

type Storage interface {
	Get(context.Context, string, int64) ([]byte, error)
	Head(context.Context, string) error
	Create(context.Context, string, []byte) error
	Walk(context.Context, string, func(string, time.Time) error) error
	Delete(context.Context, string) error
}
type descriptor struct {
	Version             int
	ID, Scope, Envelope string
}
type keys struct {
	ID                  string
	Encryption, Content []byte
	// Only the encrypted envelope records the working recipient followed
	// by the optional recovery recipient. Older envelopes omit this field.
	Recipients []string
}
type Repo struct {
	// Journal and Retry belong to one publication under the source lock.
	Journal        func([]byte) (func(), error)
	Retry          *Publication
	Storage        Storage
	Config         config.Store
	ID             string
	key            keys
	cipher         *subtle.AESGCM
	descriptorHash string
	openedBy       string
}

func Nonce() string           { var b [16]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func hash(b []byte) string    { v := sha256.Sum256(b); return hex.EncodeToString(v[:]) }
func validHash(s string) bool { _, e := hex.DecodeString(s); return len(s) == 64 && e == nil }

const maxMeta = 8 << 20
const maxBlock = 64 << 20
const descriptorPath = "v1/store.json"

func Init(ctx context.Context, st Storage, c config.Store, recipients ...*age.X25519Recipient) error {
	return InitWithID(ctx, st, c, Nonce(), nil, recipients...)
}

// InitWithID publishes the create-only descriptor last. A failed attempt
// may leave unreferenced encrypted objects, but cannot advertise a repository
// without its verified key envelope and optional sealed recovery bundle.
func InitWithID(ctx context.Context, st Storage, c config.Store, id string, recovery []byte, recipients ...*age.X25519Recipient) error {
	if e := st.Head(ctx, descriptorPath); !errors.Is(e, ErrMissing) {
		if e == nil {
			return ErrExists
		}
		return e
	}
	k := keys{ID: id, Encryption: make([]byte, 32), Content: make([]byte, 32)}
	var targets []age.Recipient
	for _, recipient := range recipients {
		k.Recipients = append(k.Recipients, recipient.String())
		targets = append(targets, recipient)
	}
	rand.Read(k.Encryption)
	rand.Read(k.Content)
	raw, _ := json.Marshal(k)
	sealed, e := secret.Seal(raw, targets...)
	if e != nil {
		return e
	}
	d := descriptor{1, k.ID, c.Repository.Deduplication, hash(sealed)}
	name := "v1/keys/" + d.Envelope + ".age"
	if e := createChecked(ctx, st, name, sealed, maxMeta); e != nil {
		return e
	}
	if recovery != nil {
		if _, e := PublishRecovery(ctx, st, recovery); e != nil {
			return fmt.Errorf("initial recovery publication failed, correct the error and retry safe init: %w", e)
		}
	}
	b, _ := json.Marshal(d)
	if err := st.Create(ctx, descriptorPath, b); err != nil {
		// A response can be lost after S3 committed our write. Only
		// accept the exact bytes we prepared, never another writer's ID.
		if stored, readErr := st.Get(ctx, descriptorPath, 4096); readErr != nil || !bytes.Equal(stored, b) {
			return err
		}
	}
	return nil
}

// PublishRecovery stores a sealed generation and checks its contents before
// returning the object key to the caller.
func PublishRecovery(ctx context.Context, st Storage, sealed []byte) (string, error) {
	key := "v1/recovery/" + hash(sealed) + ".age"
	if err := createChecked(ctx, st, key, sealed, 17<<20); err != nil {
		return "", err
	}
	return key, nil
}

func createChecked(ctx context.Context, st Storage, key string, sealed []byte, limit int64) error {
	if err := st.Create(ctx, key, sealed); err != nil {
		return err
	}
	check, err := st.Get(ctx, key, limit)
	if err != nil {
		return err
	}
	if !bytes.Equal(check, sealed) {
		return ErrCorrupt
	}
	return nil
}

func Open(ctx context.Context, st Storage, c config.Store, id *age.X25519Identity) (*Repo, error) {
	b, e := st.Get(ctx, descriptorPath, 4096)
	if e != nil {
		return nil, e
	}
	descriptorHash := hash(b)
	var d descriptor
	if json.Unmarshal(b, &d) != nil || d.Version != 1 || !validHash(d.Envelope) || d.Scope != c.Repository.Deduplication {
		return nil, errors.New("repository layout mismatch")
	}
	b, e = st.Get(ctx, "v1/keys/"+d.Envelope+".age", maxMeta)
	if e != nil {
		return nil, e
	}
	if hash(b) != d.Envelope {
		return nil, ErrCorrupt
	}
	data, e := secret.Open(b, id)
	if e != nil {
		return nil, e
	}
	var k keys
	if json.Unmarshal(data, &k) != nil || d.ID != k.ID || len(k.Encryption) != 32 || len(k.Content) != 32 {
		return nil, ErrCorrupt
	}
	primitive, e := subtle.NewAESGCM(k.Encryption)
	if e != nil {
		return nil, e
	}
	return &Repo{Storage: st, Config: c, ID: d.ID, key: k, cipher: primitive,
		descriptorHash: descriptorHash, openedBy: id.Recipient().String()}, nil
}

// CheckRecovery requires a known independent recipient for new exports.
// Legacy repositories remain readable with either original identity.
func (r *Repo) CheckRecovery(ctx context.Context, target *age.X25519Recipient) error {
	switch {
	case r.openedBy == target.String():
		return errors.New("use independent recovery identity")
	case len(r.key.Recipients) == 0:
		return r.checkConfirmation(ctx, target.String())
	case len(r.key.Recipients) == 1:
		return errors.New("repository initialized without recovery; migrate to a new store before exporting")
	case r.key.Recipients[0] == target.String():
		return errors.New("use independent recovery identity")
	case r.key.Recipients[1] != target.String():
		return errors.New("recovery recipient changed; restore the original recipient or migrate to a new store")
	}
	return nil
}

// ConfirmRecovery records only the identity that actually opened this legacy
// envelope. It cannot add a recipient or change the original key material.
func (r *Repo) ConfirmRecovery(ctx context.Context) error {
	if len(r.key.Recipients) != 0 {
		return errors.New("recovery-confirm only applies to legacy envelopes")
	}
	if e := r.put(ctx, r.confirmationKey(r.openedBy), []byte(r.openedBy)); e != nil {
		return e
	}
	return r.checkConfirmation(ctx, r.openedBy)
}

// The descriptor includes the envelope digest. Separate keys prevent an
// operator using the wrong identity from blocking later confirmation.
// As with other repo objects, put/get bind the path and repository ID.
func (r *Repo) confirmationKey(recipient string) string {
	return "v1/recovery-confirm/" + r.descriptorHash + "/" + r.mac("recovery-confirm", []byte(recipient))
}

func (r *Repo) checkConfirmation(ctx context.Context, recipient string) error {
	b, e := r.get(ctx, r.confirmationKey(recipient), 256)
	if errors.Is(e, ErrMissing) {
		return errors.New("legacy envelope lacks confirmation for this recipient; run safe recovery-confirm on a trusted machine with the original offline identity")
	}
	if e != nil {
		return e
	}
	if string(b) != recipient {
		return ErrCorrupt
	}
	return nil
}

func (r *Repo) mac(scope string, b []byte) string {
	h := hmac.New(sha256.New, r.key.Content)
	h.Write([]byte(scope + "\x00"))
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}
func (r *Repo) scope(source string) string {
	if r.Config.Repository.Deduplication == "source" {
		return "v1/by-source/" + r.mac("source", []byte(source)) + "/"
	}
	return "v1/shared/"
}
func (r *Repo) put(ctx context.Context, key string, b []byte) error {
	return r.putObject(ctx, key, b, false)
}

func (r *Repo) putObject(ctx context.Context, key string, b []byte, receipt bool) error {
	sealed, e := r.cipher.Encrypt(b, []byte(r.ID+"/"+key))
	if e != nil {
		return e
	}
	e = r.Storage.Create(ctx, key, sealed)
	if e != nil {
		// S3 can accept the final PUT before cancellation reaches the
		// client. Allow one bounded readback, never another write.
		if receipt {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
		}
		previous, readErr := r.get(ctx, key, int64(len(b)))
		if readErr == nil && bytes.Equal(previous, b) {
			return nil
		}
		if receipt && errors.Is(readErr, ErrMissing) && !refused(e) {
			return errors.Join(ErrUnconfirmed, e)
		}
		if receipt && readErr != nil && !errors.Is(readErr, ErrMissing) {
			return errors.Join(ErrUnconfirmed, e, readErr)
		}
	}
	return e
}
func (r *Repo) get(ctx context.Context, key string, max int64) ([]byte, error) {
	sealed, e := r.Storage.Get(ctx, key, max+28)
	if e != nil {
		return nil, e
	}
	b, e := r.cipher.Decrypt(sealed, []byte(r.ID+"/"+key))
	if e != nil || int64(len(b)) > max {
		return nil, fmt.Errorf("%w: %s", ErrCorrupt, key)
	}
	return b, nil
}
func (r *Repo) blockPath(source, id string) string {
	return r.scope(source) + "blocks/" + id[:2] + "/" + id
}

type Block struct {
	ID     string
	Length int
}

func (r *Repo) writeBlock(ctx context.Context, src string, b []byte, deletions map[string]string) (Block, int, error) {
	ref := Block{r.mac(r.scope(src), b), len(b)}
	name := r.blockPath(src, ref.ID)
	if len(deletions) > 0 {
		if marker, ok := deletions[hash([]byte(name))]; ok {
			return ref, 0, fmt.Errorf("unconfirmed block deletion %s", marker)
		}
	}
	e := r.Storage.Head(ctx, name)
	if e == nil {
		// Never trust a bare HEAD response as proof of content.
		_, e = r.ReadBlock(ctx, src, ref)
		return ref, 0, e
	}
	if !errors.Is(e, ErrMissing) {
		return ref, 0, e
	}
	enc := r.Config.Repository.Compression
	var buf bytes.Buffer
	if enc != "off" {
		level := gzip.DefaultCompression
		if enc == "max" {
			level = gzip.BestCompression
		}
		buf.WriteByte(1)
		z, _ := gzip.NewWriterLevel(&buf, level)
		if _, e = z.Write(b); e != nil {
			return ref, 0, e
		}
		if e = z.Close(); e != nil {
			return ref, 0, e
		}
	}
	if enc == "off" || buf.Len() > len(b) {
		buf.Reset()
		buf.WriteByte(0)
		buf.Write(b)
	}
	e = r.put(ctx, name, buf.Bytes())
	if errors.Is(e, ErrExists) {
		_, e = r.ReadBlock(ctx, src, ref)
		return ref, 0, e
	}
	return ref, buf.Len() + 28, e
}
func (r *Repo) ReadBlock(ctx context.Context, src string, ref Block) ([]byte, error) {
	if !validHash(ref.ID) || ref.Length <= 0 || ref.Length > maxBlock {
		return nil, ErrCorrupt
	}
	v, e := r.get(ctx, r.blockPath(src, ref.ID), int64(ref.Length)+1)
	if e != nil {
		return nil, e
	}
	if len(v) == 0 {
		return nil, ErrCorrupt
	}
	b := v[1:]
	switch v[0] {
	case 0:
	case 1:
		z, e := gzip.NewReader(bytes.NewReader(b))
		if e != nil {
			return nil, ErrCorrupt
		}
		defer z.Close()
		b, e = secret.Read(z, int64(ref.Length))
		if e != nil {
			return nil, ErrCorrupt
		}
	default:
		return nil, ErrCorrupt
	}
	if len(b) != ref.Length || r.mac(r.scope(src), b) != ref.ID {
		return nil, ErrCorrupt
	}
	return b, nil
}
func cleanKey(s string) bool {
	return s != "" && !strings.ContainsAny(s, "/\\\x00") && s != ".." && s != "."
}
