package main

import (
	"fmt"
	"os"
	"os/exec"
	"path"
	"strings"

	"rsc.io/script"
)

// gobuildCmd is `go build` of the generated packages a script names, answered
// from the script's testrun/ record as a `sngl build` is: verify compiles
// nothing a record says built, and -update and -verify compile it. The
// binaries go to a directory of their own rather than the script's, whose
// tree is what the record's digest names and must not differ between a
// replay and a build.
func gobuildCmd() script.Cmd {
	return script.Command(
		script.CmdUsage{
			Summary: "go build packages, answered from the script's record",
			Args:    "pkgs...",
		},
		func(s *script.State, args ...string) (script.WaitFunc, error) {
			if len(args) == 0 {
				return nil, script.ErrUsage
			}
			build := func() (string, error) {
				// go build discards what it compiles for several packages,
				// and writes one package's binary unless -o says where.
				pkgs, err := goIn(s, append([]string{"list"}, args...)...)
				if err != nil {
					return "", err
				}
				flags := []string{"build"}
				if len(strings.Fields(string(pkgs))) == 1 {
					flags = append(flags, "-o", os.DevNull)
				}
				_, err = goIn(s, append(flags, args...)...)
				return "", err
			}
			_, err := testRuns.AnswerTool(path.Join("gobuild", strings.Join(args, "+")), s.Getwd(), args, build)
			return nil, err
		},
	)
}

// gorunCmd is `go run` of a host a script writes around a generated package,
// recorded as gobuildCmd records a build.
func gorunCmd() script.Cmd {
	return script.Command(
		script.CmdUsage{
			Summary: "go run a package, answered from the script's record",
			Args:    "pkg",
		},
		func(s *script.State, args ...string) (script.WaitFunc, error) {
			if len(args) != 1 {
				return nil, script.ErrUsage
			}
			out, err := testRuns.AnswerTool(path.Join("gorun", args[0]), s.Getwd(), args, func() (string, error) {
				b, err := goIn(s, "run", args[0])
				return string(b), err
			})
			if err != nil {
				return nil, err
			}
			return func(*script.State) (string, string, error) { return out, "", nil }, nil
		},
	)
}

// gotestCmd is `go test -race` of the generated packages a script names and
// the tests it puts beside them, answered as gobuild is: what a program does
// on its own loop, which `sngl test` runs in the program's place.
func gotestCmd() script.Cmd {
	return script.Command(
		script.CmdUsage{
			Summary: "go test -race packages, answered from the script's record",
			Args:    "pkgs...",
		},
		func(s *script.State, args ...string) (script.WaitFunc, error) {
			if len(args) == 0 {
				return nil, script.ErrUsage
			}
			test := func() (string, error) {
				_, err := goIn(s, append([]string{"test", "-race", "-timeout=60s"}, args...)...)
				return "", err
			}
			_, err := testRuns.AnswerTool(path.Join("gotest", strings.Join(args, "+")), s.Getwd(), args, test)
			return nil, err
		},
	)
}

func goIn(s *script.State, args ...string) ([]byte, error) {
	c := exec.Command("go", args...)
	c.Dir = s.Getwd()
	c.Env = s.Environ()
	b, err := c.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("go %s: %w\n%s", args[0], err, b)
	}
	return b, nil
}
