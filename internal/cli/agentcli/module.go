package agentcli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"text/tabwriter"

	"gopkg.in/yaml.v3"

	"github.com/ijcodelabs/vigil/internal/module"
)

// Module lists the modules this agent knows, and installs one from
// elsewhere: the archive its catalog names, checked against the catalog's
// hashes before anything is written.
func Module(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: vigil-agent module list | install NAME [-config /etc/vigil/agent.yaml]")
	}
	sub, args := args[0], args[1:]
	fs := flag.NewFlagSet("module "+sub, flag.ExitOnError)
	cfgPath := fs.String("config", "/etc/vigil/agent.yaml", "path to the agent's YAML config file")
	var name string
	if sub == "install" {
		if len(args) == 0 || args[0] == "" || args[0][0] == '-' {
			return errors.New("usage: vigil-agent module install NAME")
		}
		name, args = args[0], args[1:]
	}
	fs.Parse(args)
	// Only the two module settings are read: the server's token may come
	// from the service's environment, which this command does not have.
	var local struct {
		ModuleDir    string   `yaml:"module_dir"`
		ModulesAllow []string `yaml:"modules_allow"`
	}
	if b, err := os.ReadFile(*cfgPath); err == nil {
		if err := yaml.Unmarshal(b, &local); err != nil {
			return fmt.Errorf("%s: %w", *cfgPath, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	dir, allow := local.ModuleDir, local.ModulesAllow
	if dir == "" {
		dir = module.DefaultDir
	}
	switch sub {
	case "list":
		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "NAME\tKIND\tVERSION\tALLOWED\tINSTALLED\tWHAT")
		for _, n := range module.Names() {
			e, _ := module.Lookup(n)
			v := e.Version
			if v == "" {
				v = "with the agent"
			}
			state := "yes"
			if err := module.Check(dir, e, os.Geteuid() == 0); errors.Is(err, module.ErrMissing) {
				state = "no"
			} else if err != nil {
				state = "refused: " + err.Error()
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%v\t%s\t%s\n", n, e.Kind, v, slices.Contains(allow, n), state, e.Title)
		}
		return w.Flush()
	case "install":
		e, ok := module.Lookup(name)
		if !ok {
			return fmt.Errorf("no module %q in this agent's catalog (vigil-agent module list)", name)
		}
		fmt.Fprintf(os.Stderr, "installing %s %s from %s\n", e.Name, e.Version, e.Source)
		p, err := module.Install(ctx, dir, e, nil)
		if err != nil {
			return err
		}
		fmt.Println("installed", p, "(archive and binary match the catalog's SHA-256)")
		if !slices.Contains(allow, name) {
			fmt.Printf("it starts once this host allows it: add %q to modules_allow in %s, and a profile asks for it\n", name, *cfgPath)
		}
		return nil
	}
	return fmt.Errorf("unknown module command %q (list, install)", sub)
}
