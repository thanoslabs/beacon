package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/thanoslabs/beacon/internal/config"
)

// configSetting registers the flag that names the configuration.
func configSetting(fs interface {
	StringVar(p *string, name, value, usage string)
}, e env, p *string) {
	def := e.getenv("BEACON_CONFIG")
	fs.StringVar(p, "config", def, "path of the configuration: a YAML file, or a directory read recursively (env BEACON_CONFIG)")
}

// readConfig loads and validates the configuration at path for a command
// that will use it, reading every secret. An empty path gives an empty
// configuration. Problems are written to stderr, one per line.
func readConfig(e env, path string) (config.Config, error) {
	if path == "" {
		return config.Config{}, nil
	}
	return checkConfig(e, path, config.LoadOptions{Getenv: e.getenv})
}

// checkConfig loads and validates the configuration at path.
func checkConfig(e env, path string, opts config.LoadOptions) (config.Config, error) {
	cfg, err := config.Read(path, opts)
	var errs config.Errors
	if errors.As(err, &errs) {
		// One problem per line, in the file:line form that editors and CI
		// annotations understand.
		for _, problem := range errs {
			fmt.Fprintln(e.stderr, problem.Error())
		}
		return cfg, fmt.Errorf("the configuration at %s is not valid: %s", path, plural(len(errs), "problem"))
	}
	return cfg, err
}

func runValidate(_ context.Context, e env, args []string) error {
	var (
		path         string
		checkSecrets bool
	)
	fs := newFlagSet(e, "validate", "Check the configuration without applying it")
	configSetting(fs, e, &path)
	fs.BoolVar(&checkSecrets, "check-secrets", false,
		"also read every secret from the environment and from files, and fail when one is missing; leave it off where the secrets are absent, as in CI")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if path == "" {
		return errors.New("the configuration path is required: set --config or BEACON_CONFIG")
	}

	var opts config.LoadOptions
	if checkSecrets {
		opts.Getenv = e.getenv
	}
	cfg, err := checkConfig(e, path, opts)
	if err != nil {
		return err
	}
	fmt.Fprintf(e.stdout, "the configuration at %s is valid: %s\n", path, objectCounts(cfg))
	return nil
}

// objectCounts counts the objects of a configuration.
func objectCounts(cfg config.Config) string {
	rules := 0
	if cfg.Routing != nil {
		rules = len(cfg.Routing.Rules)
	}
	counts := []string{
		plural(len(cfg.Sources), "source"),
		plural(len(cfg.Integrations), "integration"),
		plural(len(cfg.Teams), "team"),
		plural(len(cfg.Schedules), "schedule"),
		plural(len(cfg.EscalationPolicies), "escalation policy"),
		plural(rules, "routing rule"),
	}
	// Windows are named only when there are some, so that the line stays
	// as it was for a configuration without them.
	if n := len(cfg.MaintenanceWindows); n > 0 {
		counts = append(counts, plural(n, "maintenance window"))
	}
	if n := len(cfg.InhibitionRules); n > 0 {
		counts = append(counts, plural(n, "inhibition rule"))
	}
	return strings.Join(counts, ", ")
}

// plural writes a count with its noun.
func plural(n int, noun string) string {
	switch {
	case n == 1:
		return "1 " + noun
	case strings.HasSuffix(noun, "y"):
		return fmt.Sprintf("%d %sies", n, strings.TrimSuffix(noun, "y"))
	}
	return fmt.Sprintf("%d %ss", n, noun)
}
