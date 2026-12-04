package app

import (
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/soulteary/jsreportcard-action/internal/checker"
	"github.com/soulteary/jsreportcard-action/internal/config"
	"github.com/soulteary/jsreportcard-action/internal/model"
	"github.com/soulteary/jsreportcard-action/internal/project"
	"github.com/soulteary/jsreportcard-action/internal/report"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func Run(args []string, out, errout io.Writer, version string) int {
	opts, e := parseOptions(args, errout)
	if e != nil {
		if e == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if opts.ver {
		fmt.Fprintln(out, version)
		return 0
	}
	fail := func(e error) int { fmt.Fprintln(errout, e); return 2 }
	if e = opts.validate(); e != nil {
		return fail(e)
	}
	abs, e := projectRoot(opts.root)
	if e != nil {
		return fail(e)
	}
	c, e := opts.loadConfig(abs)
	if e != nil {
		return fail(e)
	}
	files, e := project.Discover(abs, c.Exclude)
	if e != nil {
		return fail(e)
	}
	selected, e := selectSources(abs, files, c.Include)
	if e != nil {
		return fail(e)
	}
	r, e := analyze(abs, c, selected, opts.badgeLabel)
	if e != nil {
		return fail(e)
	}
	prior, e := baselineFingerprints(resolvePath(abs, opts.baseline), r)
	if e != nil {
		return fail(e)
	}
	report.Finalize(abs, &r, prior)
	outputDir := resolvePath(abs, opts.output)
	if e = report.Write(outputDir, r); e != nil {
		return fail(e)
	}
	if e = printResult(out, r, outputDir, opts.asJSON); e != nil {
		return fail(e)
	}
	return policyExit(r, opts.policy, opts.threshold)
}

type cliOptions struct {
	root       string
	cfg        string
	mode       string
	badgeLabel string
	configMode string
	node       string
	toolDir    string
	includes   string
	configs    string
	output     string
	baseline   string
	policy     string
	threshold  float64
	asJSON     bool
	ver        bool
	positional bool
}

func parseOptions(args []string, errout io.Writer) (cliOptions, error) {
	var opts cliOptions
	fs := flag.NewFlagSet("jsreportcard-cli", flag.ContinueOnError)
	fs.SetOutput(errout)
	fs.StringVar(&opts.root, "directory", ".", "project root")
	fs.StringVar(&opts.cfg, "config", "", "JSON config relative to project root")
	fs.StringVar(&opts.mode, "mode", "", "standard or typed")
	fs.StringVar(&opts.badgeLabel, "badge-label", "js-ts", "badge label: js-ts, js or ts (display only)")
	fs.StringVar(&opts.configMode, "config-mode", "", "builtin or project (project executes trusted JS configuration)")
	fs.StringVar(&opts.node, "node", "", "Node executable")
	fs.StringVar(&opts.toolDir, "tool-dir", "", "installed toolkit directory")
	fs.StringVar(&opts.includes, "include", "", "comma-separated relative source files/directories")
	fs.StringVar(&opts.configs, "tsconfigs", "", "comma-separated tsconfig paths")
	fs.StringVar(&opts.output, "output-dir", ".jsreportcard", "report directory relative to project root")
	fs.StringVar(&opts.baseline, "baseline", "", "previous complete compatible JSON report")
	fs.StringVar(&opts.policy, "fail-on", "new-errors", "none, errors, new-errors or findings")
	fs.Float64Var(&opts.threshold, "threshold", 0, "minimum score, 0 disables")
	fs.BoolVar(&opts.asJSON, "json", false, "emit JSON, preserving exit codes")
	fs.BoolVar(&opts.ver, "version", false, "print version")
	e := fs.Parse(args)
	opts.positional = fs.NArg() != 0
	return opts, e
}

func (opts cliOptions) validate() error {
	if opts.positional {
		return fmt.Errorf("unexpected positional arguments")
	}
	if math.IsNaN(opts.threshold) || math.IsInf(opts.threshold, 0) || opts.threshold < 0 || opts.threshold > 100 {
		return fmt.Errorf("threshold must be 0..100")
	}
	switch opts.badgeLabel {
	case "js-ts", "js", "ts":
	default:
		return fmt.Errorf("badge-label must be js-ts, js or ts")
	}
	switch opts.policy {
	case "none", "errors", "new-errors", "findings":
	default:
		return fmt.Errorf("invalid fail-on policy")
	}
	return nil
}

func projectRoot(root string) (string, error) {
	abs, e := filepath.Abs(root)
	if e != nil {
		return "", e
	}
	return filepath.EvalSymlinks(abs)
}

func resolvePath(root, path string) string {
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(root, path)
}

func normalizeIncludes(abs string, c *config.Config) error {
	for i, include := range c.Include {
		c.Include[i] = strings.TrimSpace(include)
		p := resolvePath(abs, c.Include[i])
		if _, err := project.Relative(abs, p); err != nil {
			return err
		}
		if _, err := os.Stat(p); err != nil {
			return fmt.Errorf("invalid include %q: %w", include, err)
		}
	}
	for i, value := range c.TSConfigs {
		c.TSConfigs[i] = strings.TrimSpace(value)
	}
	return nil
}

func (opts cliOptions) loadConfig(abs string) (config.Config, error) {
	c, e := config.Load(resolvePath(abs, opts.cfg))
	if e != nil {
		return config.Config{}, e
	}
	if opts.mode != "" {
		c.Mode = opts.mode
	}
	if opts.configMode != "" {
		c.ConfigMode = opts.configMode
	}
	if opts.node != "" {
		c.Node = opts.node
	}
	if opts.toolDir != "" {
		c.ToolDir = opts.toolDir
	}
	if opts.includes != "" {
		c.Include = strings.Split(opts.includes, ",")
	}
	if opts.configs != "" {
		c.TSConfigs = strings.Split(opts.configs, ",")
	}
	if e := c.Validate(); e != nil {
		return config.Config{}, e
	}
	if strings.ContainsAny(c.Node, "/\\") {
		c.Node = resolvePath(abs, c.Node)
	}
	if c.ToolDir == "" {
		executable, _ := os.Executable()
		c.ToolDir = filepath.Join(filepath.Dir(executable), "tools")
	} else {
		c.ToolDir = resolvePath(abs, c.ToolDir)
	}

	if e := normalizeIncludes(abs, &c); e != nil {
		return config.Config{}, e
	}
	return c, nil
}

func selectSources(abs string, files, includes []string) ([]string, error) {
	selected := []string{}
	for _, file := range files {
		for _, include := range includes {
			path := filepath.Clean(resolvePath(abs, include))
			rel, e := project.Relative(abs, path)
			if e != nil {
				return nil, e
			}
			if rel == "." || file == rel || strings.HasPrefix(file, rel+"/") {
				selected = append(selected, file)
				break
			}
		}
	}
	if len(selected) == 0 {
		return nil, fmt.Errorf("no JS/TS source files selected")
	}
	return selected, nil
}

func analyze(abs string, c config.Config, selected []string, badgeLabel string) (model.Result, error) {
	r := model.Result{BadgeLabel: badgeLabel, Configuration: c, SchemaVersion: 1, ScoringVersion: 1, Mode: c.Mode, Files: len(selected), Checks: []model.Check{}}
	for _, tool := range []string{"eslint", "prettier"} {
		r.Checks = append(r.Checks, checker.Run(abs, selected, c, tool))
	}
	if c.Mode == "typed" {
		t := checker.Run(abs, selected, c, "typescript")
		r.Checks = append(r.Checks, t)
		if t.Status != "error" {
			r.Checks = append(r.Checks, checker.Run(abs, selected, c, "typed-eslint"))
		} else {
			r.Checks = append(r.Checks, model.Check{Tool: "typed-eslint", Status: "skipped", Error: "TypeScript context incomplete", Diagnostics: []model.Diagnostic{}})
		}
	} else {
		for _, tool := range []string{"typescript", "typed-eslint"} {
			r.Checks = append(r.Checks, model.Check{Tool: tool, Status: "skipped", Error: "requires typed mode", Diagnostics: []model.Diagnostic{}})
		}
	}
	signature, e := profileID(abs, c, r.Checks)
	if e != nil {
		return model.Result{}, e
	}
	r.Profile = signature
	return r, nil
}

func baselineFingerprints(path string, r model.Result) (map[string]int, error) {
	prior := map[string]int{}
	currentComplete := true
	for _, check := range r.Checks {
		if check.Status == "error" {
			currentComplete = false
		}
	}
	if path != "" && currentComplete {
		data, e := os.ReadFile(path)
		if e != nil {
			return nil, e
		}
		var previous model.Result
		if e = json.Unmarshal(data, &previous); e != nil {
			return nil, e
		}
		if !previous.Complete || previous.Profile != r.Profile || previous.SchemaVersion != 1 || previous.ScoringVersion != 1 {
			return nil, fmt.Errorf("baseline must be complete and match effective configuration, runtimes and tool versions")
		}
		for _, check := range previous.Checks {
			for _, d := range check.Diagnostics {
				prior[d.Fingerprint]++
			}
		}
	}
	return prior, nil
}

func printResult(out io.Writer, r model.Result, outputDir string, asJSON bool) error {
	if asJSON {
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")
		if e := encoder.Encode(r); e != nil {
			return e
		}
	} else {
		fmt.Fprintf(out, "JS/TS Report Card: %s (%s, %s)\nReports: %s\n", r.Grade, r.Mode, r.Status, outputDir)
	}
	return nil
}

func policyExit(r model.Result, policy string, threshold float64) int {
	if !r.Complete {
		return 2
	}
	violated := threshold > 0 && r.Score != nil && *r.Score < threshold
	for _, check := range r.Checks {
		for _, d := range check.Diagnostics {
			if policy == "findings" || policy == "errors" && d.Severity == "error" || policy == "new-errors" && d.Severity == "error" && d.New {
				violated = true
			}
		}
	}
	if violated {
		return 1
	}
	return 0
}

func profileID(root string, c config.Config, checks []model.Check) (string, error) {
	hash := sha256.New()
	paths, e := profileInputs(root, c.Exclude, checks)
	if e != nil {
		return "", e
	}
	seen := map[string]bool{}
	toolLock := filepath.Join(c.ToolDir, "package-lock.json")
	if _, e := os.Stat(toolLock); e == nil {
		data, e := os.ReadFile(toolLock)
		if e != nil {
			return "", e
		}
		fmt.Fprintf(hash, "tool-lock\x00%s\x00", data)
	}
	sort.Strings(paths)
	for _, p := range paths {
		if seen[p] {
			continue
		}
		seen[p] = true
		data, e := os.ReadFile(p)
		if e != nil {
			continue
		}
		rel, e := project.Relative(root, p)
		if e != nil {
			rel = "external/" + filepath.Base(p)
		}
		fmt.Fprintf(hash, "%s\x00%s\x00", rel, data)
	}
	c.Node = ""
	c.ToolDir = ""
	data, _ := json.Marshal(c)
	hash.Write(data)
	for _, check := range checks {
		fmt.Fprintf(hash, "%s\x00%s\x00%s\x00", check.Tool, check.Version, check.NodeVersion)
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

func profileInputs(root string, exclude []string, checks []model.Check) ([]string, error) {
	paths := []string{}
	e := filepath.WalkDir(root, func(p string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		rel, _ := project.Relative(root, p)
		if rel != "." && project.Excluded(rel, exclude) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		switch d.Name() {
		case "package.json", "package-lock.json", "npm-shrinkwrap.json", "pnpm-lock.yaml", "yarn.lock":
			paths = append(paths, p)
		}
		return nil
	})
	if e != nil {
		return nil, e
	}
	for _, check := range checks {
		paths = append(paths, check.ConfigurationFiles...)
	}
	return paths, nil
}
