// Package config compiles trusted Safe YAML files without opening network connections.
package config

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/robfig/cron/v3"
)

type Config struct {
	original []byte
	Version  int
	Node     *Node
	Receive  map[string]Receiver
	Runtime  Runtime
	Limits   Limits
	Keychain struct{ File, Identity string }
	Recovery *struct {
		To, Recipient string
		Keychain      bool
	}
	Metrics *struct{ Listen string }
	Share   *struct {
		URL, TTL string
		Sources  []string
	}
	Stores       map[string]Store
	Sources      map[string]Source
	Integrations map[string]Integration
}
type Node struct{ Name, Listen, Network, Parent string }
type Receiver struct {
	To          string
	Allow       []string
	Concurrency int
	Restore     string
	Maintenance Secret
}
type Runtime struct {
	Timezone, State, Cache string
	Log                    struct{ Level, Format string }
}
type Secret struct{ File, Env, Key string }
type Limits struct {
	Concurrency        int
	Bandwidth, Timeout string
	Retries            *int
	Disk               struct{ Max, Reserve string }
}
type Store struct {
	S3         S3
	Repository struct {
		Block, Compression, Deduplication string
		Identity                          Secret
	}
	Verify *struct {
		Schedule Schedule
		Parts    int
	}
}
type S3 struct {
	Profile, Bucket, Prefix string
	Credentials             Secret
	Include, Exclude        []string
}
type Schedule struct{ Cron, Every string }
type Guard struct {
	MinSize     string `json:"min_size"`
	MaxDeletion string `json:"max_deletion"`
}
type Source struct {
	Server   *Server
	S3       *S3
	To       string
	Parent   string `json:"-"`
	Schedule Schedule
	Tags     int
	Keep     map[string]int
	Guard    Guard
	Limits   Limits
}
type Server struct {
	Host, User, Root string
	Port             int
	Local            bool
	Identity         Secret
	Include, Exclude []string
	Mounts           []string
	Hooks            struct{ Before, After []string }
}
type Integration struct {
	Telegram *struct {
		Token Secret
		Chat  string
	}
	Webhook *struct {
		URL   string
		Token Secret
	}
	Heartbeat *struct {
		URL   Secret
		Every string
	}
	Events []string
}

func Bytes(s string) int64 {
	if s == "" {
		return 0
	}
	s = strings.TrimSuffix(s, "/s")
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	n, err := strconv.ParseInt(s[:i], 10, 64)
	m := map[string]int64{"B": 1, "KB": 1000, "MB": 1000000, "GB": 1000000000, "TB": 1000000000000, "MiB": 1 << 20, "GiB": 1 << 30}[s[i:]]
	if err != nil || m == 0 || n > (1<<63-1)/m {
		return -1
	}
	return n * m
}

// ParseStandard accepts empty list items and silently ignores the end of
// ranges like "*-5". Check syntax first and leave numeric bounds to cron.
var cronItem = regexp.MustCompile(`^(\*|[0-9]+(-[0-9]+)?)(/[0-9]+)?$`)

func (s Schedule) Next(t time.Time) (time.Time, error) {
	if s.Every != "" {
		if s.Cron != "" {
			return t, fmt.Errorf("cannot combine cron and every")
		}
		d, err := time.ParseDuration(s.Every)
		if err == nil && d <= 0 {
			return t, fmt.Errorf("interval must be positive")
		}
		return t.Add(d), err
	}
	for _, field := range strings.Fields(s.Cron) {
		for item := range strings.SplitSeq(field, ",") {
			if !cronItem.MatchString(item) {
				return t, fmt.Errorf("invalid cron field %q", field)
			}
		}
	}
	rule, err := cron.ParseStandard(s.Cron)
	if err != nil {
		return t, err
	}
	next := rule.Next(t)
	if next.IsZero() {
		return next, fmt.Errorf("no matching date")
	}
	return next, nil
}
func (c *Config) Defaults() {
	def := func(p *string, s string) {
		if *p == "" {
			*p = s
		}
	}
	if c.Version == 0 {
		c.Version = 1
	}
	r := &c.Runtime
	def(&r.Timezone, "UTC")
	def(&r.State, "/var/lib/safe")
	def(&r.Cache, "/var/cache/safe")
	def(&r.Log.Level, "info")
	def(&r.Log.Format, "json")
	def(&c.Keychain.File, filepath.Join(r.State, "keychain.age"))
	def(&c.Keychain.Identity, "/run/secrets/safe.agekey")
	l := &c.Limits
	if l.Concurrency == 0 {
		l.Concurrency = 1
	}
	if l.Retries == nil {
		v := 2
		l.Retries = &v
	}
	def(&l.Timeout, "3h")
	def(&l.Disk.Max, "256MiB")
	def(&l.Disk.Reserve, "512MiB")
	for k, v := range c.Receive {
		if v.Concurrency == 0 {
			v.Concurrency = 1
		}
		c.Receive[k] = v
	}
	for k, v := range c.Stores {
		def(&v.Repository.Block, "8MiB")
		def(&v.Repository.Compression, "auto")
		def(&v.Repository.Deduplication, "store")
		c.Stores[k] = v
	}
	for k, v := range c.Sources {
		if v.Server != nil {
			def(&v.Server.Root, "/")
		}
		def(&v.Limits.Timeout, l.Timeout)
		def(&v.Limits.Bandwidth, l.Bandwidth)
		if v.Limits.Retries == nil {
			v.Limits.Retries = l.Retries
		}
		c.Sources[k] = v
	}
}

func (c *Config) YAML() []byte { return append([]byte(nil), c.original...) }
