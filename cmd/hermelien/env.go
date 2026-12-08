package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
)

// envName is the environment variable for a flag: --allow-origin is
// HERMELIEN_ALLOW_ORIGIN.
func envName(flagName string) string {
	return "HERMELIEN_" + strings.ToUpper(strings.ReplaceAll(flagName, "-", "_"))
}

func usage() {
	out := flag.CommandLine.Output()
	fmt.Fprintf(out, "Usage: hermelien [flags]\n       hermelien upgrade [--force] [--check]\n\n")
	fmt.Fprintf(out, "Every flag can also be set with HERMELIEN_<FLAG> (e.g. --allow-origin is\nHERMELIEN_ALLOW_ORIGIN); a flag on the command line wins.\n")
	fmt.Fprintf(out, "Set HERMELIEN_USERNAME and HERMELIEN_PASSWORD to require a login.\n\nFlags:\n")
	flag.PrintDefaults()
}

// applyEnv sets every flag of fs that wasn't given on the command line from
// its HERMELIEN_<NAME> environment variable, if set. Call it after Parse: a
// flag on the command line wins over the environment.
func applyEnv(fs *flag.FlagSet, lookup func(string) (string, bool)) error {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	var err error
	fs.VisitAll(func(f *flag.Flag) {
		if err != nil || given[f.Name] || f.Name == "version" {
			return
		}
		name := envName(f.Name)
		if v, ok := lookup(name); ok {
			if e := fs.Set(f.Name, v); e != nil {
				err = fmt.Errorf("%s=%q: %w", name, v, e)
			}
		}
	})
	return err
}
