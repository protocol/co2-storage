package api

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestSplitArgsKeepsShellSyntaxLiteral(t *testing.T) {
	cases := map[string][]string{
		"":                           nil,
		"  -o  out:/outputs ":        {"-o", "out:/outputs"},
		"echo a;id $(id) `id` | cat": {"echo", "a;id", "$(id)", "`id`", "|", "cat"},
		`sh -c 'echo a; id'`:         {"sh", "-c", "echo a; id"},
		`echo "a \"b\" \n $(x)"`:     {"echo", `a "b" \n $(x)`},
		`a\ b "" c`:                  {"a b", "", "c"},
	}
	for in, want := range cases {
		got, err := splitArgs(in)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("splitArgs(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{`echo 'a`, `echo "a`, `echo a\`} {
		if _, err := splitArgs(in); err == nil {
			t.Errorf("splitArgs(%q) succeeded; want error", in)
		}
	}
}

const (
	testCID  = "QmYwAPJzv5CZsnA625s3Xf2nemtYgPpHdWEz79ojWnPbdG"
	testCID2 = "QmT78zSuBmuS4z925WZfrqQ1qHaJ56DQaTfyMUF7F8ff5o"
	testSwm  = "/ip4/127.0.0.1/tcp/4001"
)

func TestBacalhauRunArgsNormalDockerJob(t *testing.T) {
	flags := []string{"--cpu=1", "--memory=2Gb", "--id-only", "--wait=false", "--ipfs-swarm-addrs=" + testSwm}
	cases := []struct {
		job, inputs string
		want        []string
	}{
		{"custom-docker-job-without-inputs", "", nil},
		{"custom-docker-job-with-url-inputs", "https://example.com/a",
			[]string{"--input-urls=https://example.com/a"}},
		{"custom-docker-job-with-cid-inputs", testCID + "," + testCID2,
			[]string{"--inputs=" + testCID + "," + testCID2}},
	}
	for _, c := range cases {
		got, err := bacalhauRunArgs(c.job, "--cpu 1 --memory=2Gb", c.inputs, "ghcr.io/acme/app:1.2",
			`sh -c "ls; $(id)"`, testSwm)
		want := append(append([]string{"docker", "run"}, c.want...), flags...)
		want = append(want, "ghcr.io/acme/app:1.2", "--", "sh", "-c", "ls; $(id)")
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %q, %v; want %q", c.job, got, err, want)
		}
	}
	got, err := bacalhauRunArgs("url-dataset", "", "https://example.com/a", "ubuntu", "", testSwm)
	want := []string{"docker", "run", "--input-urls=https://example.com/a", "--id-only", "--wait=false",
		"--ipfs-swarm-addrs=" + testSwm, "ubuntu"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("url-dataset: got %q, %v; want %q", got, err, want)
	}
}

func TestBacalhauRunArgsNormalWasmJob(t *testing.T) {
	got, err := bacalhauRunArgs("bacalhau wasm", "--timeout=60", testCID2, testCID, "main -x", "s")
	want := []string{"wasm", "run", "--timeout=60", "--id-only", "--wait=false", "--ipfs-swarm-addrs=s",
		"-i=" + testCID2 + ":/inputs", testCID, "--", "main", "-x"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
	got, err = bacalhauRunArgs("bacalhau wasm", "", "ipfs://"+testCID2, testCID, "", "s")
	want = []string{"wasm", "run", "--id-only", "--wait=false", "--ipfs-swarm-addrs=s",
		"-i=ipfs://" + testCID2 + ":/inputs", testCID, "--"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ipfs:// input: got %q, %v; want %q", got, err, want)
	}
	got, err = bacalhauRunArgs("bacalhau wasm", "", "", testCID, "", "s")
	want = []string{"wasm", "run", "--id-only", "--wait=false", "--ipfs-swarm-addrs=s", testCID, "--"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("no inputs: got %q, %v; want %q", got, err, want)
	}
	for _, mod := range []string{"ubuntu", "", testCID + " -x"} {
		if _, err := bacalhauRunArgs("bacalhau wasm", "", "", mod, "", "s"); err == nil {
			t.Errorf("wasm module %q accepted; want error", mod)
		}
	}
	if _, err := bacalhauRunArgs("bacalhau wasm", "", testCID+","+testCID2, testCID, "", "s"); err == nil {
		t.Error("two wasm inputs accepted; want error")
	}
}

func TestBacalhauRunArgsRejectsUnsupportedOption(t *testing.T) {
	for _, p := range []string{"--network=full", "--privileged", "-v", "x", "--cpu", "--cpu=1 --cpu=2",
		"--cpu 1 --cpu=2", "--cpu=1;id", "--memory=1PB", "--gpu=100", "--timeout=-1", "--cpu --memory"} {
		if _, err := bacalhauRunArgs("custom-docker-job-without-inputs", p, "", "ubuntu", "", testSwm); err == nil {
			t.Errorf("parameters %q accepted; want error", p)
		}
	}
	got, err := bacalhauRunArgs("custom-docker-job-without-inputs", "  ", "", "ubuntu", "", testSwm)
	if err != nil || got[2] != "--id-only" {
		t.Errorf("empty parameters: got %q, %v", got, err)
	}
	got, err = bacalhauRunArgs("custom-docker-job-without-inputs", "--gpu 1 --timeout 30 --cpu=500m", "", "ubuntu", "", testSwm)
	if err != nil || !reflect.DeepEqual(got[2:5], []string{"--gpu=1", "--timeout=30", "--cpu=500m"}) {
		t.Errorf("canonical options: got %q, %v", got, err)
	}
}

func TestBacalhauRunArgsRejectsMalformedImageRef(t *testing.T) {
	for _, img := range []string{"ubuntu --entrypoint sh", "-v", "ubuntu;rm", "", "a b", "UPPER/x",
		strings.Repeat("a", 300), "-ubuntu", "ubuntu\n-v", "a@sha256:abc"} {
		if _, err := bacalhauRunArgs("custom-docker-job-without-inputs", "", "", img, "", testSwm); err == nil {
			t.Errorf("image %q accepted; want error", img)
		}
	}
	for _, img := range []string{"ubuntu", "ubuntu:22.04", "localhost:5000/team/app_x.y-z:v1",
		"ghcr.io/acme/app@sha256:" + strings.Repeat("a", 64)} {
		if _, err := bacalhauRunArgs("custom-docker-job-without-inputs", "", "", img, "", testSwm); err != nil {
			t.Errorf("image %q rejected: %v", img, err)
		}
	}
	if _, err := bacalhauRunArgs("custom-docker-job-without-inputs", "", "", "ubuntu", `echo "a`, ""); err == nil {
		t.Error("unbalanced quote in commands accepted; want error")
	}
	for _, job := range []string{"url-data", "unknown", ""} {
		if _, err := bacalhauRunArgs(job, "", "", "ubuntu", "", ""); err == nil {
			t.Errorf("job type %q accepted; want error", job)
		}
	}
}

func TestValidateInputsAndSwarmRejectMalformed(t *testing.T) {
	for _, in := range []string{"ftp://example.com/a", "https://", "example.com", "https://a.com/x y",
		"https://a.com/a,https://b.com", "javascript:alert(1)", ""} {
		if validateInputs("custom-docker-job-with-url-inputs", []string{in}) == nil {
			t.Errorf("url input %q accepted; want error", in)
		}
	}
	for _, in := range []string{"not-a-cid", "", testCID + ";id", "../x", "ipfs://not-a-cid", "ipfs://"} {
		if validateInputs("custom-docker-job-with-cid-inputs", []string{in}) == nil {
			t.Errorf("cid input %q accepted; want error", in)
		}
		if validateInputs("bacalhau wasm", []string{in}) == nil {
			t.Errorf("wasm input %q accepted; want error", in)
		}
	}
	for _, a := range []string{"x", "", "/ip4/1.2.3/tcp/1", "/ip4/127.0.0.1/tcp/4001;id"} {
		if validateSwarm([]string{a}) == nil {
			t.Errorf("swarm %q accepted; want error", a)
		}
	}
	if validateInputs("custom-docker-job-with-url-inputs", []string{"https://example.com/a?b=c"}) != nil ||
		validateInputs("custom-docker-job-with-cid-inputs", []string{testCID}) != nil ||
		validateInputs("bacalhau wasm", []string{"ipfs://" + testCID}) != nil ||
		validateInputs("custom-docker-job-without-inputs", nil) != nil ||
		validateSwarm([]string{testSwm}) != nil || validateSwarm(nil) != nil {
		t.Error("valid inputs or swarm rejected")
	}
}

func TestBacalhauRunArgsCommandTokensOnlyAfterDashDash(t *testing.T) {
	for _, job := range []string{"custom-docker-job-without-inputs", "bacalhau wasm"} {
		img := "ubuntu"
		if job == "bacalhau wasm" {
			img = testCID
		}
		got, err := bacalhauRunArgs(job, "--cpu=1", "", img, "--network=full --privileged", testSwm)
		if err != nil {
			t.Fatal(err)
		}
		dd := indexOf(got, "--")
		if dd < 0 || !reflect.DeepEqual(got[dd+1:], []string{"--network=full", "--privileged"}) ||
			indexOf(got[:dd], "--network=full") >= 0 || indexOf(got[:dd], "--privileged") >= 0 {
			t.Errorf("%s: command tokens misplaced in %q", job, got)
		}
	}
}

func TestBacalhauRunArgsNoRunnerFlagAfterImage(t *testing.T) {
	jobs := map[string]string{"custom-docker-job-without-inputs": "", "custom-docker-job-with-url-inputs": "https://example.com/a",
		"custom-docker-job-with-cid-inputs": testCID, "url-dataset": "https://example.com/a", "bacalhau wasm": testCID2}
	for job, in := range jobs {
		img := "ubuntu"
		if job == "bacalhau wasm" {
			img = testCID
		}
		got, err := bacalhauRunArgs(job, "--cpu=1 --gpu=1", in, img, "run --id-only -i=x", testSwm)
		if err != nil {
			t.Fatal(err)
		}
		i := indexOf(got, img)
		for _, a := range got[i+1:] {
			if a != "--" && !strings.HasPrefix(a, "run") && a != "--id-only" && a != "-i=x" {
				t.Errorf("%s: unexpected arg %q after image in %q", job, a, got)
			}
		}
		if strings.Contains(strings.Join(got[i+1:], " "), "--wait") || strings.Contains(strings.Join(got[i+1:], " "), "swarm") ||
			strings.Contains(strings.Join(got[i+1:], " "), "--cpu") || strings.Contains(strings.Join(got[i+1:], " "), "--inputs") ||
			strings.Contains(strings.Join(got[i+1:], " "), "input-urls") {
			t.Errorf("%s: runner flag after image in %q", job, got)
		}
		if job != "url-dataset" && (indexOf(got[:i], "--id-only") < 0 || got[i+1] != "--") {
			t.Errorf("%s: --id-only not before image or -- missing in %q", job, got)
		}
	}
}

func indexOf(s []string, v string) int {
	for i, x := range s {
		if x == v {
			return i
		}
	}
	return -1
}

func TestParseBacalhauDescribe(t *testing.T) {
	out := []byte("Job:\n  ID: x\nState:\n  State: Completed\n  Executions:\n" +
		"  - State: Completed\n    PublishedResults:\n      CID: QmOne\n" +
		"  - State: Failed\n    PublishedResults: {}\n")
	state, cids, err := parseBacalhauDescribe(out)
	if err != nil || state != "Completed" || !reflect.DeepEqual(cids, []string{"QmOne"}) {
		t.Fatalf("got %q, %q, %v", state, cids, err)
	}

	state, _, err = parseBacalhauDescribe([]byte("State:\n  State: InProgress\n"))
	if err != nil || state != "" {
		t.Fatalf("non-terminal state: got %q, %v; want empty", state, err)
	}
	if _, _, err := parseBacalhauDescribe([]byte("State: [")); err == nil {
		t.Fatal("malformed YAML accepted; want error")
	}
}

// fakeDescribe replays synthetic describe YAML through parseBacalhauDescribe.
func fakeDescribe(calls *int, outs ...string) func(string) (string, []string, string, error) {
	return func(string) (string, []string, string, error) {
		o := outs[len(outs)-1]
		if *calls < len(outs) {
			o = outs[*calls]
		}
		*calls++
		state, cids, err := parseBacalhauDescribe([]byte(o))
		return state, cids, "", err
	}
}

func TestPollBacalhauJobOutcomes(t *testing.T) {
	running := "State:\n  State: InProgress\n"
	done := "State:\n  State: Completed\n  Executions:\n  - PublishedResults:\n      CID: QmOne\n  - PublishedResults:\n      CID: QmTwo\n"
	cases := []struct {
		name    string
		outs    []string
		calls   int
		cid     string
		message string
		pin     bool
	}{
		{"last poll still running", []string{running}, 3, "Error", "timed out after 3 status checks; job not finished", false},
		{"completed on poll 2", []string{running, done}, 2, "QmOne\nQmTwo", "", true},
		{"completed without CID", []string{"State:\n  State: Completed\n"}, 1, "Error", "completed without a published result CID", false},
		{"error", []string{"State:\n  State: Error\n"}, 1, "Error", "Error", false},
		{"cancelled", []string{"State:\n  State: Cancelled\n"}, 1, "Error", "Cancelled", false},
	}
	for _, c := range cases {
		n := 0
		state, cids, err := pollBacalhauJob("id", 3, 0, fakeDescribe(&n, c.outs...))
		cid, msg, pin := jobOutcome(state, cids, err, 3)
		if n != c.calls || cid != c.cid || msg != c.message || pin != c.pin {
			t.Errorf("%s: calls=%d cid=%q msg=%q pin=%v; want %d %q %q %v", c.name, n, cid, msg, pin, c.calls, c.cid, c.message, c.pin)
		}
	}
}

func TestPollBacalhauJobDescribeFailure(t *testing.T) {
	for name, d := range map[string]func(string) (string, []string, string, error){
		"error":  func(string) (string, []string, string, error) { return "", nil, "", errors.New("boom") },
		"stderr": func(string) (string, []string, string, error) { return "Completed", []string{"Qm"}, "warn", nil },
	} {
		state, cids, err := pollBacalhauJob("id", 3, 0, d)
		cid, msg, pin := jobOutcome(state, cids, err, 3)
		if err == nil || cid != "Error" || msg != "status check failed" || pin {
			t.Errorf("%s: err=%v cid=%q msg=%q pin=%v", name, err, cid, msg, pin)
		}
	}
}
