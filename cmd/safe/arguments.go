package main

import (
	"errors"
	"flag"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

type commandSpec struct {
	min, max int
	flags    string
}

// Counts exclude the command and any subcommand.
var localCommands = map[string]commandSpec{
	"help":             {},
	"--help":           {},
	"read":             {},
	"version":          {},
	"gateway":          {0, 0, "socket listen"},
	"share":            {1, 1, "c path all ttl"},
	"shares":           {0, 0, "c remote"},
	"revoke":           {1, 1, "c remote"},
	"serve":            {0, 0, "c allow-hooks"},
	"validate":         {0, 0, "c"},
	"init":             {1, 1, "c"},
	"plan":             {1, 1, "c"},
	"run":              {1, 1, "c allow-hooks"},
	"snapshots":        {1, 1, "c"},
	"holds":            {1, 1, "c"},
	"approve":          {2, 2, "c"},
	"reject":           {2, 2, "c"},
	"restore":          {2, 2, "c into"},
	"recover":          {1, 2, "c into bundle"},
	"verify":           {1, 1, "c full"},
	"prune":            {1, 1, "c remote apply maintenance-file"},
	"cleanup":          {1, 1, "c allow-hooks"},
	"recovery-confirm": {1, 1, "c"},
	"recovery-export":  {0, 0, "c"},
	"keygen":           {0, 0, "out"},
	"keychain init":    {0, 0, "c"},
	"keychain list":    {0, 0, "c"},
	"keychain put":     {1, 1, "c"},
}

var networkCommands = map[string]commandSpec{
	"network ls":       {},
	"network use":      {1, 1, ""},
	"network create":   {1, 1, "c"},
	"network identity": {0, 0, "c"},
	"network admin":    {0, 0, "c"},
	"network join":     {0, 1, "c pin"},
	"network invite":   {1, 1, "network id ttl access"},
	"network revoke":   {1, 1, "network"},
	"node invite":      {1, 1, "network id ttl access"},
	"node revoke":      {1, 1, "network"},
	"user invite":      {1, 1, "network on allow id ttl access"},
	"user revoke":      {1, 1, "network"},
	"login":            {0, 1, "pin"},
	"nodes":            {0, 0, "network"},
	"members":          {0, 0, "network"},
	"status":           {0, 1, "network"},
	"run":              {1, 1, "network"},
	"snapshots":        {1, 1, "network"},
	"holds":            {1, 1, "network"},
	"approve":          {2, 2, "network"},
	"reject":           {2, 2, "network"},
	"restore":          {1, 1, "network"},
	"download":         {1, 1, "network path all into"},
	"share":            {1, 1, "network path all ttl"},
	"shares":           {0, 0, "network remote"},
	"revoke":           {1, 1, "network remote"},
	"prune":            {1, 1, "network remote apply"},
}

// Issued grant IDs are 12 bytes encoded as 16 unpadded base64url characters.
var dashGrant = regexp.MustCompile(`^-[A-Za-z0-9_-]{15}$`)

// Flags may precede or follow positionals. Parse one flag and its value at a
// time so a real "--" always protects the entire remainder of the command.
func parseArgs(fs *flag.FlagSet, args []string) ([]string, []string, error) {
	var pos, flags []string
	for len(args) > 0 {
		arg := args[0]
		if arg == "--" {
			pos = append(pos, args[1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" || fs.Name() == "revoke" && dashGrant.MatchString(arg) {
			pos = append(pos, arg)
			args = args[1:]
			continue
		}
		name, _, inline := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if slices.Contains(flags, name) {
			return nil, nil, fmt.Errorf("duplicate flag --%s", name)
		}
		n := 1
		f := fs.Lookup(name)
		if f != nil && !inline && len(args) > 1 {
			if b, ok := f.Value.(interface{ IsBoolFlag() bool }); !ok || !b.IsBoolFlag() {
				// Use --out=--name for literal option-like filenames.
				next, _, _ := strings.Cut(args[1], "=")
				if strings.HasPrefix(next, "--") || strings.HasPrefix(next, "-") && fs.Lookup(next[1:]) != nil {
					return nil, nil, fmt.Errorf("flag needs an argument: --%s", name)
				}
				n++
			}
		}
		if err := fs.Parse(args[:n]); err != nil {
			return nil, nil, err
		}
		if f.Value.String() == "" {
			return nil, nil, fmt.Errorf("--%s requires a nonempty value", name)
		}
		flags = append(flags, name)
		args = args[n:]
	}
	return pos, flags, nil
}

func checkArgs(command string, pos, flags []string, network bool) error {
	commands := localCommands
	if network {
		commands = networkCommands
	}
	name := command
	switch command {
	case "keychain", "network", "node", "user":
		if len(pos) == 0 {
			return fmt.Errorf("%s requires a subcommand", command)
		}
		name += " " + pos[0]
		pos = pos[1:]
	}
	spec, ok := commands[name]
	if !ok || strings.Contains(command, " ") {
		if name != command {
			return fmt.Errorf("unknown %s operation, run safe help", command)
		}
		return errors.New("unknown command, run safe help")
	}
	if slices.Contains(pos, "") {
		return fmt.Errorf("%s requires nonempty positional arguments", name)
	}
	if len(pos) < spec.min || len(pos) > spec.max {
		switch command {
		case "validate":
			return errors.New("validate takes no positional arguments, use -c PATH to select a YAML file")
		case "recovery-confirm":
			return errors.New("recovery-confirm requires one store")
		}
		switch {
		case spec.min != spec.max:
			return fmt.Errorf("%s requires %d or %d positional arguments", name, spec.min, spec.max)
		case spec.max == 0:
			return fmt.Errorf("%s takes no positional arguments", name)
		case spec.max == 1:
			return fmt.Errorf("%s requires one positional argument", name)
		default:
			return fmt.Errorf("%s requires %d positional arguments", name, spec.max)
		}
	}
	allowed := strings.Fields(spec.flags)
	for _, f := range flags {
		if !slices.Contains(allowed, f) {
			if command == "restore" && network && f == "into" {
				return errors.New("network restore uses the receiver's configured restore root")
			}
			return fmt.Errorf("%s does not accept --%s", name, f)
		}
	}
	return nil
}
