package api

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"gopkg.in/yaml.v3"
)

// splitArgs splits s into words the way a POSIX shell splits plain words,
// single-quoted strings, double-quoted strings and backslash escapes, but it
// performs no expansion, globbing, redirection, piping or command
// substitution: characters such as ; | & $ ( ) and backticks stay literal
// parts of a word. An empty or all-whitespace s yields no words. An
// unterminated quote or a trailing backslash is an error.
func splitArgs(s string) ([]string, error) {
	var words []string
	var word strings.Builder
	inWord, escaped := false, false
	var quote rune // 0 outside quotes, otherwise '\'' or '"'

	for _, r := range s {
		switch {
		case escaped:
			// inside double quotes a backslash only escapes $ ` " \ and newline
			if quote == '"' && !strings.ContainsRune("$`\"\\\n", r) {
				word.WriteRune('\\')
			}
			word.WriteRune(r)
			escaped = false
		case quote == '\'':
			if r == '\'' {
				quote = 0
			} else {
				word.WriteRune(r)
			}
		case quote == '"':
			switch r {
			case '"':
				quote = 0
			case '\\':
				escaped = true
			default:
				word.WriteRune(r)
			}
		case r == '\\':
			escaped, inWord = true, true
		case r == '\'' || r == '"':
			quote, inWord = r, true
		case r == ' ' || r == '\t' || r == '\n':
			if inWord {
				words = append(words, word.String())
				word.Reset()
				inWord = false
			}
		default:
			word.WriteRune(r)
			inWord = true
		}
	}
	if quote != 0 || escaped {
		return nil, errors.New("unterminated quote or trailing backslash")
	}
	if inWord {
		words = append(words, word.String())
	}
	return words, nil
}

// bacalhauRunArgs returns the argument list (without the program name) that
// starts a bacalhau job of the given type. parameters, container and commands
// are split with splitArgs; inputs and swarm are passed as single flag values.
// The result is meant for exec.Command("bacalhau", args...), so no shell ever
// interprets user input. Unknown job types, including "url-data" which has no
// bacalhau command, and unbalanced quotes return an error.
func bacalhauRunArgs(job, parameters, inputs, container, commands, swarm string) ([]string, error) {
	params, err := splitArgs(parameters)
	if err != nil {
		return nil, fmt.Errorf("parameters: %w", err)
	}
	image, err := splitArgs(container)
	if err != nil {
		return nil, fmt.Errorf("container: %w", err)
	}
	cmds, err := splitArgs(commands)
	if err != nil {
		return nil, fmt.Errorf("commands: %w", err)
	}

	join := func(parts ...[]string) []string {
		var args []string
		for _, p := range parts {
			args = append(args, p...)
		}
		return args
	}
	flags := []string{"--id-only", "--wait=false", "--ipfs-swarm-addrs=" + swarm}
	docker := join([]string{"docker", "run"}, params, flags)

	switch job {
	case "url-dataset":
		return join(docker, []string{"--input-urls=" + inputs}, image), nil
	case "custom-docker-job-without-inputs":
		return join(docker, image, []string{"--"}, cmds), nil
	case "custom-docker-job-with-url-inputs":
		return join(docker, []string{"--input-urls=" + inputs}, image, []string{"--"}, cmds), nil
	case "custom-docker-job-with-cid-inputs":
		return join(docker, []string{"--inputs=" + inputs}, image, []string{"--"}, cmds), nil
	case "bacalhau wasm":
		return join([]string{"wasm", "run"}, image, cmds, params, flags, []string{"-i=" + inputs + ":/inputs"}), nil
	}
	return nil, fmt.Errorf("unsupported job type %q", job)
}

// parseBacalhauDescribe reads the YAML printed by `bacalhau describe`. It
// returns the job state only when it is terminal (Completed, Error or
// Cancelled) and an empty string otherwise, plus the CID of every execution
// that published one. Malformed YAML returns an error.
func parseBacalhauDescribe(out []byte) (string, []string, error) {
	var desc struct {
		State struct {
			State      string `yaml:"State"`
			Executions []struct {
				PublishedResults struct {
					CID string `yaml:"CID"`
				} `yaml:"PublishedResults"`
			} `yaml:"Executions"`
		} `yaml:"State"`
	}
	if err := yaml.Unmarshal(out, &desc); err != nil {
		return "", nil, err
	}

	var state string
	switch desc.State.State {
	case "Completed", "Error", "Cancelled":
		state = desc.State.State
	}
	var cids []string
	for _, e := range desc.State.Executions {
		if e.PublishedResults.CID != "" {
			cids = append(cids, e.PublishedResults.CID)
		}
	}
	return state, cids, nil
}

// describeBacalhauJob runs `bacalhau describe <id>` without a shell, mirrors
// its output to the process stdout/stderr as before, and parses the result
// with parseBacalhauDescribe. The CLI's stderr text is returned so callers can
// keep treating any stderr output as a failed check.
func describeBacalhauJob(id string) (string, []string, string, error) {
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd := exec.Command("bacalhau", "describe", id)
	cmd.Stdout = io.MultiWriter(os.Stdout, &stdoutBuf)
	cmd.Stderr = io.MultiWriter(os.Stderr, &stderrBuf)
	if err := cmd.Run(); err != nil {
		return "", nil, stderrBuf.String(), err
	}
	state, cids, err := parseBacalhauDescribe(stdoutBuf.Bytes())
	return state, cids, stderrBuf.String(), err
}
