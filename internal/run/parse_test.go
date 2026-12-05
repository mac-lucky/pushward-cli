package run

import (
	"bytes"
	"encoding/json"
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
// resource, so it is read while applying.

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
