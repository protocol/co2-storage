package api

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/ipfs/go-cid"
	"github.com/multiformats/go-multiaddr"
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

var (
	imageRefRe = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?::[0-9]{1,5})?` +
		`(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*` +
		`(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(?:@sha256:[a-f0-9]{64})?$`)

	// allowed runner options and the pattern their value must match
	optionRes = map[string]*regexp.Regexp{
		"--cpu":     regexp.MustCompile(`^[0-9]+(\.[0-9]+)?m?$`),
		"--memory":  regexp.MustCompile(`^[0-9]+(\.[0-9]+)?(Kb|Mb|Gb|Tb|Ki|Mi|Gi|Ti|KB|MB|GB|TB)?$`),
		"--gpu":     regexp.MustCompile(`^[0-9]{1,2}$`),
		"--timeout": regexp.MustCompile(`^[0-9]{1,6}$`),
	}
)

// validateImageRef checks that s is exactly one conservative Docker image
// reference: lowercase registry/path components, optional :port, optional
// :tag, optional @sha256:<64 hex>, at most 255 bytes, no whitespace and no
// leading '-'. Anything else, including the empty string, is an error.
func validateImageRef(s string) error {
	if len(s) > 255 || !imageRefRe.MatchString(s) {
		return errors.New("container is not a valid image reference")
	}
	return nil
}

// validateCID checks that s parses as a CID (github.com/ipfs/go-cid).
// what names the field in the error. It has no side effects.
func validateCID(what, s string) error {
	if _, err := cid.Decode(s); err != nil {
		return fmt.Errorf("%s is not a valid CID", what)
	}
	return nil
}

// validateInputs checks the inputs of a job: for job types whose name
// contains "url" every input must be an http/https URL with a host and no
// comma or whitespace; for all other types every input must parse as a CID,
// optionally written as ipfs://<cid> (the argv keeps the entry as given).
// An empty list is valid.
func validateInputs(job string, inputs []string) error {
	for _, in := range inputs {
		if strings.Contains(job, "url") {
			u, err := url.Parse(in)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
				strings.ContainsAny(in, ", \t\r\n") {
				return errors.New("inputs: not a valid http/https URL")
			}
		} else if err := validateCID("inputs entry", strings.TrimPrefix(in, "ipfs://")); err != nil {
			return err
		}
	}
	return nil
}

// validateSwarm checks that every entry parses as a multiaddr
// (github.com/multiformats/go-multiaddr). An empty list is valid. Server
// configured swarm addresses are trusted and not passed through here.
func validateSwarm(swarm []string) error {
	for _, a := range swarm {
		if _, err := multiaddr.NewMultiaddr(a); err != nil {
			return errors.New("swarm: not a valid multiaddr")
		}
	}
	return nil
}

// parseRunOptions turns the free-text parameters field into canonical
// "--name=value" flags. Only --cpu, --memory, --gpu and --timeout are
// accepted, as "--name=value" or "--name value", each at most once and with a
// value matching its pattern. Unknown flags, positionals, duplicates and bad
// values are errors. An empty string means no options.
func parseRunOptions(parameters string) ([]string, error) {
	toks := strings.Fields(parameters)
	var out []string
	seen := map[string]bool{}
	for i := 0; i < len(toks); i++ {
		name, val, hasVal := strings.Cut(toks[i], "=")
		re, ok := optionRes[name]
		if !ok {
			return nil, errors.New("parameters: unsupported option or positional argument")
		}
		if seen[name] {
			return nil, fmt.Errorf("parameters: duplicate option %s", name)
		}
		seen[name] = true
		if !hasVal {
			if i+1 >= len(toks) {
				return nil, fmt.Errorf("parameters: missing value for %s", name)
			}
			i++
			val = toks[i]
		}
		if !re.MatchString(val) {
			return nil, fmt.Errorf("parameters: invalid value for %s", name)
		}
		out = append(out, name+"="+val)
	}
	return out, nil
}

// bacalhauRunArgs returns the argument list (without the program name) that
// starts a bacalhau job of the given type, for exec.Command("bacalhau",
// args...), so no shell ever interprets user input. Every runner flag (the
// canonical options from parseRunOptions, --id-only, --wait=false, swarm and
// inputs flags) comes before the single validated image or module, and the
// workload argv (commands, split with splitArgs) comes only after a literal
// "--". Docker shape: docker run <flags> <image> [-- <cmds>]; WASM shape: wasm
// run <flags> <module-cid> -- <cmds>, with at most one input CID passed as
// -i=<cid>:/inputs. inputs is a comma-joined list; its entries and swarm are
// validated by the caller (validateInputs, validateSwarm) except for the WASM
// single-input rule enforced here. Unknown job types (including "url-data",
// which has no bacalhau command), invalid image or CID, bad options and
// unbalanced quotes return an error.
//
// CLI compatibility, from reading the upstream source at release tags (not
// run against a node): the Docker --inputs and --input-urls flags exist up
// to v0.3.25 (v0.3.26 replaced them with --input), and from v0.3.24 on,
// describe reports State.Executions, which parseBacalhauDescribe reads.
// wasm run has no -i flag up to v0.3.25; from v0.3.26, -i takes a storage
// spec, and the v1.1.0 parser accepts ipfs://<cid>:/inputs but not a bare
// CID. We found --cpu/--memory/--gpu on wasm run only from v1.1.0. No
// release we read accepts both the Docker and the WASM input forms, so the
// node's version decides which path works.
func bacalhauRunArgs(job, parameters, inputs, container, commands, swarm string) ([]string, error) {
	opts, err := parseRunOptions(parameters)
	if err != nil {
		return nil, err
	}
	cmds, err := splitArgs(commands)
	if err != nil {
		return nil, fmt.Errorf("commands: %w", err)
	}

	flags := append(opts, "--id-only", "--wait=false", "--ipfs-swarm-addrs="+swarm)
	tail := append([]string{"--"}, cmds...)
	var head []string
	switch job {
	case "url-dataset":
		head, tail = []string{"docker", "run", "--input-urls=" + inputs}, nil
	case "custom-docker-job-without-inputs":
		head = []string{"docker", "run"}
	case "custom-docker-job-with-url-inputs":
		head = []string{"docker", "run", "--input-urls=" + inputs}
	case "custom-docker-job-with-cid-inputs":
		head = []string{"docker", "run", "--inputs=" + inputs}
	case "bacalhau wasm":
		if err := validateCID("container", container); err != nil {
			return nil, err
		}
		head = []string{"wasm", "run"}
		if strings.Contains(inputs, ",") {
			return nil, errors.New("inputs: at most one input is supported for wasm jobs")
		}
		if inputs != "" {
			flags = append(flags, "-i="+inputs+":/inputs")
		}
	default:
		return nil, fmt.Errorf("unsupported job type %q", job)
	}
	if job != "bacalhau wasm" {
		if err := validateImageRef(container); err != nil {
			return nil, err
		}
	}
	args := append(head, flags...)
	args = append(args, container)
	return append(args, tail...), nil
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

// pollBacalhauJob calls describe up to maxLaps times, sleeping every before
// each call, and stops at the first terminal state. State and CIDs always come
// from the same call; the state is "" when maxLaps checks never saw a terminal
// state. A describe error or any stderr output is returned as an error.
func pollBacalhauJob(id string, maxLaps int, every time.Duration,
	describe func(string) (string, []string, string, error)) (string, []string, error) {
	for i := 0; i < maxLaps; i++ {
		time.Sleep(every)
		state, cids, stderr, err := describe(id)
		if err != nil {
			return "", nil, err
		}
		if stderr != "" {
			return "", nil, errors.New(stderr)
		}
		if state != "" {
			return state, cids, nil
		}
	}
	return "", nil, nil
}

// jobOutcome maps a poll result to what is stored for the job: the job_cid
// value (a joined CID list on success, otherwise "Error"), its message, and
// whether the result should be queued for pinning. The poll error text is not
// stored, so CLI stderr never reaches the database.
func jobOutcome(state string, cids []string, pollErr error, maxLaps int) (cid, message string, pin bool) {
	switch {
	case pollErr != nil:
		return "Error", "status check failed", false
	case state == "Completed" && len(cids) > 0:
		return strings.Join(cids, "\n"), "", true
	case state == "Completed":
		return "Error", "completed without a published result CID", false
	case state == "":
		return "Error", fmt.Sprintf("timed out after %d status checks; job not finished", maxLaps), false
	}
	return "Error", state, false
}
