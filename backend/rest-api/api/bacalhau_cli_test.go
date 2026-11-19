package api

import (
	"reflect"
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

func TestBacalhauRunArgs(t *testing.T) {
	got, err := bacalhauRunArgs("custom-docker-job-with-cid-inputs", "-o out:/outputs", "QmA,QmB",
		"ubuntu", `sh -c "ls; $(id)"`, "/ip4/127.0.0.1/tcp/4001")
	want := []string{"docker", "run", "-o", "out:/outputs", "--id-only", "--wait=false",
		"--ipfs-swarm-addrs=/ip4/127.0.0.1/tcp/4001", "--inputs=QmA,QmB", "ubuntu", "--", "sh", "-c", "ls; $(id)"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}

	got, err = bacalhauRunArgs("bacalhau wasm", "", "QmA", "QmWasm", "main", "s")
	want = []string{"wasm", "run", "QmWasm", "main", "--id-only", "--wait=false", "--ipfs-swarm-addrs=s", "-i=QmA:/inputs"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}

	for _, job := range []string{"url-data", "unknown", ""} {
		if _, err := bacalhauRunArgs(job, "", "", "ubuntu", "", ""); err == nil {
			t.Errorf("job type %q accepted; want error", job)
		}
	}
	if _, err := bacalhauRunArgs("custom-docker-job-without-inputs", "", "", "ubuntu", `echo "a`, ""); err == nil {
		t.Error("unbalanced quote in commands accepted; want error")
	}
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
