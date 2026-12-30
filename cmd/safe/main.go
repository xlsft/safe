package main

import (
	"flag"
	"fmt"
	"github.com/xlsft/safe/config"
	"os"
)

func main() {
	if e := run(os.Args[1:]); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
func run(args []string) error {
	if len(args) == 0 || args[0] != "validate" {
		return fmt.Errorf("usage: safe validate [-c safe.yaml]")
	}
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	p := fs.String("c", "safe.yaml", "configuration path")
	if e := fs.Parse(args[1:]); e != nil {
		return e
	}
	c, e := config.Load(*p)
	if e != nil {
		return e
	}
	fmt.Printf("valid: %d sources, %d stores\n", len(c.Sources), len(c.Stores))
	return nil
}
