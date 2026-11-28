package router

import (
	"bytes"
	"fmt"
	"os/exec"
	"strings"
)

// Runner runs the router's own tools (ip, nft). Tests swap in a fake.
type Runner interface {
	Run(name string, args []string, stdin string) (string, error)
}

// ExecRunner runs real commands.
type ExecRunner struct{}

func (ExecRunner) Run(name string, args []string, stdin string) (string, error) {
	cmd := exec.Command(name, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(errOut.String()))
	}
	return out.String(), nil
}

// maxRuleDeletes bounds the repeated deletion of one rule priority.
const maxRuleDeletes = 32

// runAll runs commands in order and stops at the first failure.
func runAll(r Runner, commands [][]string) error {
	for _, c := range commands {
		if _, err := r.Run(c[0], c[1:], ""); err != nil {
			return err
		}
	}
	return nil
}

// ClearRouting removes the rules, routes and nft table, ignoring what is not
// there. Rule deletion repeats, so stray duplicates go too.
func ClearRouting(r Runner) {
	for _, c := range ClearCommands() {
		repeat := 1
		if len(c) > 3 && c[2] == "rule" {
			repeat = maxRuleDeletes
		}
		for i := 0; i < repeat; i++ {
			if _, err := r.Run(c[0], c[1:], ""); err != nil {
				break
			}
		}
	}
}

// ApplyRouting replaces the nft table, then installs the routes and rules,
// starting from a clean slate so a re-apply leaves one copy.
func ApplyRouting(r Runner, c *Config, t TunnelFacts) error {
	ClearRouting(r)
	if _, err := r.Run("nft", []string{"-f", "-"}, NftRuleset(c, t)); err != nil {
		return err
	}
	return runAll(r, RoutingCommands(c, t))
}
