package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/urfave/cli/v3"
)

//go:embed porcupine/SKILL.md
var skillTemplate string

var skillVersion = regexp.MustCompile(`^(dev|v?[0-9]{1,9}\.[0-9]{1,9}\.[0-9]{1,9})$`)

// Allow setup to bind an unedited skill from another CLI release.
func unmodifiedSkill(existing []byte) bool {
	before, after, ok := strings.Cut(skillTemplate, "{{VERSION}}")
	if !ok {
		return false
	}
	rest, ok := strings.CutPrefix(string(existing), before)
	if !ok {
		return false
	}
	label, ok := strings.CutSuffix(rest, after)
	return ok && skillVersion.MatchString(label)
}

func bundledSkill() []byte {
	return []byte(strings.ReplaceAll(skillTemplate, "{{VERSION}}", version))
}

func skillsCommand() *cli.Command {
	return &cli.Command{
		Name: "skills", Usage: "Manage local agent skills",
		Commands: []*cli.Command{{
			Name: "install", Usage: "Install the bundled skill in .agents and .claude under the current directory (offline)",
			Action: func(_ context.Context, c *cli.Command) error {
				if c.NArg() != 0 {
					return errors.New("usage: porcupine skills install")
				}
				body := bundledSkill()
				if err := syncSkills(".", body, false, nil); err != nil {
					return err
				}
				if err := syncSkills(".", body, true, nil); err != nil {
					return err
				}
				_, err := fmt.Fprintln(c.Root().Writer, ".agents/skills/porcupine/SKILL.md\n.claude/skills/porcupine/SKILL.md")
				return err
			},
		}},
	}
}
