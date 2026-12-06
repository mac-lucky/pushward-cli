package run

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The fixtures in testdata are real output, recorded from the configurations
// in testdata/src:
//
//	terraform apply -auto-approve -json   (Terraform 1.17.2)
//	tofu apply -auto-approve -json        (OpenTofu 1.13.10)
//	packer build -machine-readable        (Packer 1.16.3)
//
// with the -fail configuration for the failed runs, destroy -auto-approve
// -json after the apply, and terraform apply -json without -auto-approve.
// The -data runs and the plan -json runs use the terraform-data
// configuration: a data source read during the plan and one that waits on a
// resource, so it is read while applying. Then, in Docker:
//
//	terraform apply -auto-approve -json -parallelism=2   (Terraform 1.14.9)
//	packer build -machine-readable .                     (Packer 1.16.3, docker plugin 1.1.2)
//	vagrant up --provider=docker                         (Vagrant 2.3.8, the docker provider)
//
// terraform-nodes and terraform-nodes-fail: six resources whose local-exec
// sleeps 12s, one failing; terraform-planfail reads an undeclared variable;
// terraform-apply-nochange applies the terraform configuration a second
// time, with nothing to apply. packer-docker: the docker builder, two shell
// provisioners and a docker-tag post-processor; -fail's second provisioner
// exits 1. packer-ssh: the null builder with an SSH communicator to a
// container whose sshd started a few seconds after packer; -fail's host has
// no sshd, so SSH times out. vagrant: one machine (vagrant-up-one), three one after another
// (--no-parallel, -seq), side by side (-parallel), side by side with
// --machine-readable (-mr), and three whose second image does not exist,
// one after another (-fail, -fail-mr) and side by side (-fail-parallel,
// -fail-parallel-mr). vagrant-ansible: one machine with sshd, provisioned by
// ansible (ansible-core 2.19) whose second task fails (-fail, -fail-mr), and
// the slow playbook stopped with Ctrl-C while a task runs (-stop).

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// feed runs data through a stream with p in chunks of size n, and returns
// what the user saw and the log.
func feed(t *testing.T, p parser, raw bool, data []byte, n int) (string, *outputLog) {
	t.Helper()
	log := newOutputLog()
	log.parse = p
	var out bytes.Buffer
	s := newStream(log, &out, p, raw)
	for len(data) > 0 {
		k := min(n, len(data))
		if _, err := s.Write(data[:k]); err != nil {
			t.Fatal(err)
		}
		data = data[k:]
	}
	s.flush()
	return out.String(), log
}

// tfText is what the terminal shows of a -json stream: each @message, and
// a diagnostic's detail.
func tfText(t *testing.T, data []byte) string {
	t.Helper()
	var b strings.Builder
	for l := range bytes.SplitSeq(bytes.TrimSpace(data), []byte("\n")) {
		var ev struct {
			Message    string `json:"@message"`
			Diagnostic struct {
				Detail string `json:"detail"`
			} `json:"diagnostic"`
		}
		if err := json.Unmarshal(l, &ev); err != nil {
			t.Fatal(err)
		}
		b.WriteString(ev.Message + "\n")
		if d := strings.TrimSpace(ev.Diagnostic.Detail); d != "" {
			b.WriteString(d + "\n")
		}
	}
	return b.String()
}

func TestTerraformFixtures(t *testing.T) {
	for _, tc := range []struct {
		file        string
		done, total int
		failures    []string
		line        string
	}{
		{"terraform-apply.jsonl", 3, 3, nil, "Outputs: 0"},
		{"tofu-apply.jsonl", 3, 3, nil, "Outputs: 0"},
		{"terraform-destroy.jsonl", 3, 3, nil, "Destroy complete! Resources: 3 destroyed."},
		{"tofu-destroy.jsonl", 3, 3, nil, "Destroy complete! Resources: 3 destroyed."},
		{"terraform-apply-fail.jsonl", 1, 2, []string{
			"Errored: terraform_data.app",
			"terraform_data.app: local-exec provisioner error: Error running command 'echo deploying app; exit 3': exit status 3. Output: deploying app",
		}, "Error: local-exec provisioner error"},
		{"tofu-apply-fail.jsonl", 1, 2, []string{
			"Errored: terraform_data.app",
			"terraform_data.app: local-exec provisioner error: Error running command 'echo deploying app; exit 3': exit status 3. Output: deploying app",
		}, "Error: local-exec provisioner error"},
		{"terraform-apply-data.jsonl", 2, 2, nil, "Outputs: 0"},
		{"tofu-apply-data.jsonl", 2, 2, nil, "Outputs: 0"},
		// A plan applies nothing: no bar.
		{"terraform-plan.jsonl", 0, 0, nil, "Plan: 2 to add, 0 to change, 0 to destroy."},
		{"tofu-plan.jsonl", 0, 0, nil, "Plan: 2 to add, 0 to change, 0 to destroy."},
		{"terraform-apply-noapprove.jsonl", 0, 0, []string{
			"Plan file or auto-approve required: Terraform cannot ask for interactive approval when -json is set. You can either apply a saved plan file, or enable the -auto-approve option.",
		}, "Error: Plan file or auto-approve required"},
	} {
		data := fixture(t, tc.file)
		for _, raw := range []bool{false, true} {
			// Whole reads and reads that split lines and escapes.
			for _, n := range []int{len(data), 7} {
				out, log := feed(t, newTerraform(), raw, data, n)
				want := tfText(t, data)
				if raw {
					want = string(data)
				}
				if out != want {
					t.Errorf("%s raw=%v chunk %d: printed\n%s\nwant\n%s", tc.file, raw, n, out, want)
				}
				_, _, p := log.snapshot()
				if p == nil {
					t.Fatalf("%s: no progress", tc.file)
				}
				if p.done != tc.done || p.total != tc.total || p.line != tc.line || strings.Join(p.failures, "|") != strings.Join(tc.failures, "|") {
					t.Errorf("%s raw=%v: done %d/%d line %q failures %q", tc.file, raw, p.done, p.total, p.line, p.failures)
				}
				// The last lines a notification quotes are the text, not JSON.
				if _, recent, _ := log.snapshot(); len(recent) == 0 || strings.HasPrefix(recent[len(recent)-1], "{") {
					t.Errorf("%s raw=%v: recent %q", tc.file, raw, recent)
				}
			}
		}
	}
}

// While resources are applied the card names the one that spoke last, not
// one that just finished next to it.
func TestTerraformLineWhileApplying(t *testing.T) {
	data := fixture(t, "terraform-apply.jsonl")
	lines := bytes.SplitAfter(data, []byte("\n"))
	upTo := func(n int) *progress {
		_, log := feed(t, newTerraform(), false, bytes.Join(lines[:n], nil), len(data))
		_, _, p := log.snapshot()
		return p
	}
	// After the plan: no bar until something is applied, as a plan may be
	// all the command does.
	if p := upTo(5); p.total != 0 || p.done != 0 || p.line != "Plan: 3 to add, 0 to change, 0 to destroy." {
		t.Errorf("after the plan: %+v", p)
	}
	// The first resource starts: the bar, with the plan's total.
	if p := upTo(6); p.total != 3 || p.done != 0 {
		t.Errorf("applying: %+v", p)
	}
	// app and network start, network finishes: app is still running.
	if p := upTo(8); p.done != 1 || p.line != "terraform_data.app: Creating..." {
		t.Errorf("one done: %+v", p)
	}
	// db's provisioner speaks while it runs.
	if p := upTo(13); p.done != 2 || p.line != "terraform_data.db: (local-exec): migrating schema" {
		t.Errorf("provisioning: %+v", p)
	}
	if p := upTo(14); p.line != "terraform_data.db: Still creating... [10s elapsed]" {
		t.Errorf("still creating: %+v", p)
	}
}

// Reads of data sources are not changes: the bar counts none of them, neither
// the one the plan reads nor the one read while applying, after the resource
// it waits on.
func TestTerraformDataSourceReads(t *testing.T) {
	for _, file := range []string{"terraform-apply-data.jsonl", "tofu-apply-data.jsonl"} {
		data := fixture(t, file)
		lines := bytes.SplitAfter(data, []byte("\n"))
		upTo := func(n int) *progress {
			_, log := feed(t, newTerraform(), false, bytes.Join(lines[:n], nil), len(data))
			_, _, p := log.snapshot()
			return p
		}
		if p := upTo(3); p.done != 0 || p.total != 0 {
			t.Errorf("%s: the plan's read: %+v", file, p)
		}
		if p := upTo(11); p.done != 1 || p.total != 2 {
			t.Errorf("%s: a created and the data source read: %+v", file, p)
		}
		if p := upTo(12); p.done != 1 || p.total != 2 || p.line != "terraform_data.b: Creating..." {
			t.Errorf("%s: b being created: %+v", file, p)
		}
	}
}

// A script that applies more than once starts each run's bar empty, with that
// run's own total; a saved plan's apply, which plans nothing, keeps the total
// of the plan run before it.
func TestTerraformRunsBackToBack(t *testing.T) {
	first, second := fixture(t, "terraform-apply-data.jsonl"), fixture(t, "terraform-apply.jsonl")
	at := func(data []byte, n int) *progress {
		t.Helper()
		lines := bytes.SplitAfter(data, []byte("\n"))
		_, log := feed(t, newTerraform(), false, bytes.Join(lines[:n], nil), 7)
		_, _, p := log.snapshot()
		return p
	}
	both := append(append([]byte(nil), first...), second...)
	n := bytes.Count(first, []byte("\n"))
	if p := at(both, n); p.done != 2 || p.total != 2 {
		t.Errorf("first run: %+v", p)
	}
	if p := at(both, n+5); p.done != 0 || p.total != 0 || p.line != "Plan: 3 to add, 0 to change, 0 to destroy." {
		t.Errorf("second run's plan: %+v", p)
	}
	if p := at(both, n+6); p.done != 0 || p.total != 3 {
		t.Errorf("second run starts applying: %+v", p)
	}
	if p := at(both, bytes.Count(both, []byte("\n"))); p.done != 3 || p.total != 3 {
		t.Errorf("second run done: %+v", p)
	}

	// terraform plan -out then terraform apply of that plan: the apply's
	// stream has its version line and no plan.
	lines := bytes.SplitAfter(second, []byte("\n"))
	saved := bytes.Join(append(append(append([][]byte(nil), lines[:5]...), lines[0]), lines[5:]...), nil)
	if p := at(saved, 7); p.done != 0 || p.total != 3 {
		t.Errorf("saved plan starts applying: %+v", p)
	}
	if p := at(saved, bytes.Count(saved, []byte("\n"))); p.done != 3 || p.total != 3 {
		t.Errorf("saved plan done: %+v", p)
	}
}

// Output that is not in the format goes through as it is, and the card stays
// the plain run's.
func TestParsersFallBack(t *testing.T) {
	in := "Initializing...\n{not json\n{\"valid\":\"json, no type\"}\n1234 not packer\n\x1b[1mBold\x1b[0m\npartial"
	for _, p := range []parser{newTerraform(), newPacker()} {
		out, log := feed(t, p, false, []byte(in), 5)
		line, _, pr := log.snapshot()
		if out != in || pr != nil || line != "partial" {
			t.Errorf("%T: printed %q, progress %+v, line %q", p, out, pr, line)
		}
	}
	// A line longer than the cap is not held for parsing.
	long := "{" + strings.Repeat("x", maxLine+10) + "}\n"
	out, _ := feed(t, newTerraform(), false, []byte(long), 32<<10)
	if out != long {
		t.Errorf("long line: %d bytes printed of %d", len(out), len(long))
	}
}

func TestPackerFixtures(t *testing.T) {
	ok := fixture(t, "packer-build.csv")
	out, log := feed(t, newPacker(), false, ok, 9)
	for _, want := range []string{
		"==> image.null.base: installing packages\n",
		"==> image.null.base: hardening, step 2\n",
		"\n==> Builds finished. The artifacts of successful builds are:\n",
		"--> image.null.base: Did not export anything. This is the null builder\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("printed %q, missing %q", out, want)
		}
	}
	if strings.Contains(out, "artifact,") || strings.Contains(out, "PACKER_COMMA") || strings.Contains(out, ",ui,") {
		t.Errorf("CSV in the text: %q", out)
	}
	_, _, p := log.snapshot()
	if p == nil || p.total != 0 || p.line != "image.null.base: Did not export anything. This is the null builder" || len(p.failures) != 0 {
		t.Errorf("progress %+v", p)
	}

	fail := fixture(t, "packer-build-fail.csv")
	_, log = feed(t, newPacker(), false, fail, len(fail))
	_, _, p = log.snapshot()
	want := "Failed build image.null.base: Script exited with non-zero exit status: 4. Allowed exit codes are: [0]"
	if p == nil || len(p.failures) != 1 || p.failures[0] != want {
		t.Errorf("failures %+v", p)
	}

	if out, _ := feed(t, newPacker(), true, fail, 13); out != string(fail) {
		t.Errorf("--raw printed %q", out)
	}
}

func TestVagrantFixtures(t *testing.T) {
	for _, tc := range []struct {
		file, args  string
		done, total int
		failures    []string
	}{
		{"vagrant-up-one.txt", "up --provider=docker", 0, 0, nil},
		{"vagrant-up-seq.txt", "up --provider=docker --no-parallel", 2, 3, nil},
		// Side by side, nothing in the text says a machine is up.
		{"vagrant-up-parallel.txt", "up --provider=docker", 0, 0, nil},
		{"vagrant-up-mr.csv", "up --provider=docker --machine-readable", 3, 3, nil},
		{"vagrant-up-fail.txt", "up --provider=docker --no-parallel", 1, 3,
			[]string{"db: A Docker command executed by Vagrant didn't complete successfully!"}},
		{"vagrant-up-fail-mr.csv", "up --provider=docker --no-parallel --machine-readable", 1, 3,
			[]string{"db: A Docker command executed by Vagrant didn't complete successfully!"}},
		// Side by side, vagrant ends on one error with a part per machine
		// that failed.
		{"vagrant-up-fail-parallel.txt", "up --provider=docker", 0, 0,
			[]string{"db: A Docker command executed by Vagrant didn't complete successfully!"}},
		{"vagrant-up-fail-parallel-mr.csv", "up --provider=docker --machine-readable", 2, 3,
			[]string{"db: A Docker command executed by Vagrant didn't complete successfully!"}},
		// A script that runs vagrant --machine-readable: the CSV is read
		// all the same.
		{"vagrant-up-mr.csv", "", 3, 3, nil},
		{"vagrant-up-fail-parallel-mr.csv", "", 2, 3,
			[]string{"db: A Docker command executed by Vagrant didn't complete successfully!"}},
		// ansible prints the playbook's text unprefixed, warnings and play
		// banners, before vagrant's error: that error is the failure.
		{"vagrant-up-ansible-fail.txt", "up --provider=docker", 0, 0,
			[]string{"web: Ansible failed to complete successfully."}},
		{"vagrant-up-ansible-fail-mr.csv", "up --provider=docker --machine-readable", 0, 0,
			[]string{"web: Ansible failed to complete successfully."}},
		// Ctrl-C: ansible's own line comes right before vagrant's error.
		{"vagrant-up-ansible-stop.txt", "up --provider=docker", 0, 0,
			[]string{"web: [ERROR]: User interrupted execution Ansible failed to complete successfully."}},
	} {
		data := fixture(t, tc.file)
		csv := strings.HasSuffix(tc.file, ".csv")
		for _, raw := range []bool{false, true} {
			for _, n := range []int{len(data), 7} {
				out, log := feed(t, newVagrant(strings.Fields(tc.args), nil), raw, data, n)
				switch {
				case raw || !csv:
					// The text, or with --raw the CSV, goes through as it is.
					if out != string(data) {
						t.Errorf("%s raw=%v chunk %d: printed\n%s", tc.file, raw, n, out)
					}
				case strings.Contains(out, ",ui,") || strings.Contains(out, "VAGRANT_COMMA") || !strings.Contains(out, "==> web: Creating the container...\n"):
					t.Errorf("%s chunk %d: printed\n%s", tc.file, n, out)
				}
				_, recent, p := log.snapshot()
				if p == nil || !p.fromLog || p.done != tc.done || p.total != tc.total || strings.Join(p.failures, "|") != strings.Join(tc.failures, "|") {
					t.Errorf("%s raw=%v chunk %d: progress %+v", tc.file, raw, n, p)
				}
				if len(recent) == 0 || strings.Contains(recent[len(recent)-1], ",ui,") {
					t.Errorf("%s raw=%v: recent %q", tc.file, raw, recent)
				}
			}
		}
	}
}

// vagrant up names its machines before it starts the first: the count is
// there once a line that is not one of those comes, and grows as the next
// machine speaks when they come up one after another.
func TestVagrantCount(t *testing.T) {
	at := func(file, args string, n int) *progress {
		t.Helper()
		_, log := feed(t, newVagrant(strings.Fields(args), nil), false, upTo(t, file, n), 1<<20)
		_, _, p := log.snapshot()
		return p
	}
	const seq = "up --provider=docker --no-parallel"
	for _, tc := range []struct {
		n, done, total int
	}{
		{2, 0, 0}, // still naming machines
		{3, 0, 0}, // the third, which may not be the last
		{4, 0, 3}, // web speaks: three machines
		{11, 0, 3},
		{12, 1, 3}, // db speaks: web is up
		{20, 2, 3}, // cache speaks
	} {
		if p := at("vagrant-up-seq.txt", seq, tc.n); p.done != tc.done || p.total != tc.total {
			t.Errorf("after %d lines: %d of %d, want %d of %d", tc.n, p.done, p.total, tc.done, tc.total)
		}
	}
	// A provider that brings up one machine at a time needs no flag; one
	// that may not, like docker, does.
	virtualbox := strings.ReplaceAll(string(fixture(t, "vagrant-up-seq.txt")), "'docker' provider", "'virtualbox' provider")
	_, log := feed(t, newVagrant([]string{"up"}, nil), false, []byte(virtualbox), 64)
	if _, _, p := log.snapshot(); p.done != 2 || p.total != 3 {
		t.Errorf("virtualbox: %+v", p)
	}
	if p := at("vagrant-up-seq.txt", "up", 20); p.total != 0 {
		t.Errorf("docker without --no-parallel: %+v", p)
	}
	// vagrant brings them up one after another with VAGRANT_NO_PARALLEL
	// set to anything, an empty value too.
	for _, val := range []string{"1", ""} {
		env := func(k string) (string, bool) { return val, k == "VAGRANT_NO_PARALLEL" }
		_, log = feed(t, newVagrant([]string{"up"}, env), false, fixture(t, "vagrant-up-seq.txt"), 64)
		if _, _, p := log.snapshot(); p.total != 3 {
			t.Errorf("VAGRANT_NO_PARALLEL=%q: %+v", val, p)
		}
	}
	// Past what a card takes, the timer stays.
	var many strings.Builder
	for i := range MaxSteps + 1 {
		fmt.Fprintf(&many, "Bringing machine 'm%d' up with 'docker' provider...\n", i)
	}
	many.WriteString("==> m0: Creating the container...\n")
	_, log = feed(t, newVagrant([]string{"up", "--no-parallel"}, nil), false, []byte(many.String()), 64)
	if _, _, p := log.snapshot(); p.total != 0 {
		t.Errorf("%d machines: %+v", MaxSteps+1, p)
	}
}

// The failure names the machine and the first sentence of vagrant's error,
// joined across vagrant's line wraps; noise after it, and a stray line a
// machine spoke after, are not it.
func TestVagrantError(t *testing.T) {
	for name, tc := range map[string]struct {
		in, want string
	}{
		"wrapped": {
			"Bringing machine 'default' up with 'virtualbox' provider...\n==> default: Box 'nope' could not be found. Attempting to find and install...\n" +
				"The box 'nope' could not be found or\ncould not be accessed in the remote catalog. If this is a private\nbox on HashiCorp's Vagrant Cloud, please verify you're logged in via\n",
			"default: The box 'nope' could not be found or could not be accessed in the remote catalog.",
		},
		"the last block": {
			"==> web: Running provisioner: shell...\nsome tool's own line\n==> web: Machine booted and ready!\nVagrant timed out while waiting for the machine to boot.\n",
			"web: Vagrant timed out while waiting for the machine to boot.",
		},
		"before any machine": {"There are errors in the configuration of this machine. Please fix\nthe following errors and try again:\n", ""},
		"no sentence":        {"==> db: Starting...\nfailed with\nno end\n", "db: failed with no end"},
		// A sentence does not run on past its paragraph, and vagrant's later
		// paragraphs say more about the error: the first one is it.
		"paragraphs": {"==> db: Starting...\nfailed with\n\nno end\n\nStderr: boom.\n", "db: failed with"},
		// While a provisioner runs, its tool's text may come first, without
		// the machine's name: vagrant's error is the last paragraph.
		"provisioner": {"==> web: Running provisioner: ansible...\n    web: Running ansible-playbook...\n[WARNING]: A warning.\n\nPLAY [all] ***\n\n" +
			"Ansible failed to complete successfully. Any error output should be\nvisible above.\n", "web: Ansible failed to complete successfully."},
		// The provisioner is done once vagrant says something else about the
		// machine.
		"after provisioning": {"==> web: Running provisioner: shell...\n==> web: Machine booted and ready!\nThe first paragraph.\n\nThe second one.\n", "web: The first paragraph."},
		// Machines that came up side by side: one error at the end, a part
		// per machine that failed, an unexpected error's heading wrapped
		// before the machine.
		"side by side": {
			"==> db: Creating the container...\n==> db: An error occurred. The error will be shown after all tasks complete.\n==> web: Starting container...\n" +
				batchError + "\nAny errors that occurred are shown below.\n\n" +
				"An error occurred while executing the action on the 'db'\nmachine. Please handle this error then try again:\n\n" +
				"A Docker command executed by Vagrant didn't complete successfully!\nThe command run along with the output from the command is shown\nbelow.\n\n" +
				"An unexpected error occurred when executing the action on the\n'cache' machine. Please report this as a bug:\n\n" +
				"undefined method `id' for nil\n",
			"db: A Docker command executed by Vagrant didn't complete successfully!|cache: undefined method `id' for nil",
		},
	} {
		_, log := feed(t, newVagrant(nil, nil), false, []byte(tc.in), 5)
		_, _, p := log.snapshot()
		if got := strings.Join(p.failures, "|"); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	// Stopped while the playbook ran, before vagrant printed anything more
	// (a SIGTERM ends it at once): the task it stopped in, not the warnings
	// the playbook began with.
	_, log := feed(t, newVagrant([]string{"up"}, nil), false, upTo(t, "vagrant-up-ansible-stop.txt", 30), 64)
	if _, _, p := log.snapshot(); len(p.failures) != 1 || !strings.HasPrefix(p.failures[0], "web: TASK [Wait for the app] ***") {
		t.Errorf("stopped in a task: %q", p.failures)
	}
}

// In a pipe vagrant's errors come on stderr, read apart from stdout: a line
// a machine printed on stdout may come in the middle of the error vagrant
// ends on, or before all of it. The failure still names the machine that
// failed and its error.
func TestVagrantErrorStreams(t *testing.T) {
	var stdout, stderr []byte
	inErr := false
	for _, l := range bytes.SplitAfter(fixture(t, "vagrant-up-fail-parallel.txt"), []byte("\n")) {
		// vagrant prints errors on stderr: a machine's note that one
		// occurred, and the error it ends on.
		inErr = inErr || bytes.HasPrefix(l, []byte(batchError))
		if inErr || bytes.Contains(l, []byte("The error will be shown after all tasks complete.")) {
			stderr = append(stderr, l...)
		} else {
			stdout = append(stdout, l...)
		}
	}
	half := bytes.Index(stderr, []byte("A Docker command"))
	type chunk struct {
		err bool
		b   []byte
	}
	for name, chunks := range map[string][]chunk{
		"stdout first":  {{false, stdout}, {true, stderr}},
		"stderr first":  {{true, stderr}, {false, stdout}},
		"stdout inside": {{true, stderr[:half]}, {false, stdout}, {true, stderr[half:]}},
	} {
		log := newOutputLog()
		log.parse = newVagrant([]string{"up", "--provider=docker"}, nil)
		out := newStream(log, io.Discard, log.parse, false)
		errOut := newStream(log, io.Discard, nil, false)
		for _, c := range chunks {
			s := out
			if c.err {
				s = errOut
			}
			if _, err := s.Write(c.b); err != nil {
				t.Fatal(err)
			}
		}
		out.flush()
		_, _, p := log.snapshot()
		if got := strings.Join(p.failures, "|"); got != "db: A Docker command executed by Vagrant didn't complete successfully!" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// vagrant's text goes through as it is, also a line that starts with a digit
// but is not --machine-readable output.
func TestVagrantTextDigits(t *testing.T) {
	in := "==> web: Starting container...\n12,3,4 is not a line of it\n1796548928,web,UI,info\n2 machines\n"
	for _, n := range []int{len(in), 3} {
		out, log := feed(t, newVagrant(nil, nil), false, []byte(in), n)
		if out != in {
			t.Errorf("chunk %d: printed %q", n, out)
		}
		if line, _, _ := log.snapshot(); line != "2 machines" {
			t.Errorf("chunk %d: line %q", n, line)
		}
	}
}

// On a terminal, vagrant's text goes out as it comes, as it did before vagrant
// had a reader: a line redrawn with carriage returns or a prompt with no
// newline, of vagrant ssh -c, shows at once even when it starts with a digit,
// as soon as it can't be a line of --machine-readable output. Such a line is
// held until it ends, and its text printed in its place.
func TestVagrantTextAsItComes(t *testing.T) {
	for _, tc := range []struct {
		writes, printed []string
	}{
		{
			[]string{"1048576 bytes (1.0 MB) copied\r", "2097152 bytes (2.1 MB) copied\r", "\n"},
			[]string{"1048576 bytes (1.0 MB) copied\r", "2097152 bytes (2.1 MB) copied\r", "\n"},
		},
		{
			[]string{"3 files will be deleted, continue? "},
			[]string{"3 files will be deleted, continue? "},
		},
		// Digits alone may still be the timestamp.
		{
			[]string{"1048", "576 bytes copied\r"},
			[]string{"", "1048576 bytes copied\r"},
		},
		{
			[]string{"1796548928,", "web,ui,info,==> web: Creating", " the container...\n", "2 machines? "},
			[]string{"", "", "==> web: Creating the container...\n", "2 machines? "},
		},
	} {
		log := newOutputLog()
		log.parse = newVagrant([]string{"ssh", "-c", "sh"}, nil)
		var out bytes.Buffer
		s := newStream(log, &out, log.parse, false)
		want := ""
		for i, w := range tc.writes {
			if _, err := s.Write([]byte(w)); err != nil {
				t.Fatal(err)
			}
			if want += tc.printed[i]; out.String() != want {
				t.Errorf("%q, after %q: printed %q, want %q", tc.writes, w, out.String(), want)
			}
		}
	}
}
