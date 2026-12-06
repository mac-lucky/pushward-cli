package run

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// cardAt replays data through a stream the way Run reads argv's output, a
// line at a time, and returns the card with each running content that
// differed from the one before.
func cardAt(t *testing.T, argv []string, opts Options, data []byte) (*card, []map[string]any) {
	t.Helper()
	log := newOutputLog()
	log.parse = chooseParser(opts.withDefaults().Progress, argv, nil)
	s := newStream(log, &bytes.Buffer{}, log.parse, false)
	if opts.Name == "" {
		opts.Name = "n"
	}
	if opts.Slug == "" {
		opts.Slug = "s"
	}
	c := &card{opts: opts.withDefaults(), log: log}
	var seen []map[string]any
	for _, l := range bytes.SplitAfter(data, []byte("\n")) {
		if len(l) == 0 {
			continue
		}
		if _, err := s.Write(l); err != nil {
			t.Fatal(err)
		}
		r := c.running()
		if len(seen) == 0 || !sameJSON(r, seen[len(seen)-1]) {
			seen = append(seen, r)
		}
	}
	s.flush()
	return c, seen
}

var (
	done    = outcome{took: 252 * time.Second}
	failed  = outcome{code: 1, took: 36 * time.Second}
	stopped = outcome{code: 130, signal: "SIGINT", stopped: true, took: 3 * time.Second}
)

// The cards the defaults draw are the ones pushward 1.19.0 drew, byte for
// byte: terraform's bar, packer's and any command's timer, and vagrant's
// timer for one machine that came up. testdata/cards-v1.19.0.txt holds what
// 1.19.0 sent for the same output at every change while running, at each
// end, and in each notification.
func TestDefaultCardsUnchanged(t *testing.T) {
	want := map[string][]string{}
	f, err := os.Open(filepath.Join("testdata", "cards-v1.19.0.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		name, rest, _ := strings.Cut(sc.Text(), " ")
		want[name] = append(want[name], rest)
	}
	cases := []struct {
		name, argv, file      string
		noOutput, successOnly bool
	}{
		{"terraform-apply", "terraform apply -auto-approve -json", "terraform-apply.jsonl", false, false},
		{"terraform-apply-fail", "terraform apply -auto-approve -json", "terraform-apply-fail.jsonl", false, false},
		{"tofu-apply-data", "tofu apply -auto-approve -json", "tofu-apply-data.jsonl", false, false},
		{"terraform-plan", "terraform plan -json", "terraform-plan.jsonl", false, false},
		{"terraform-noapprove", "terraform apply -json", "terraform-apply-noapprove.jsonl", false, false},
		{"terraform-apply-no-output", "terraform apply -auto-approve -json", "terraform-apply.jsonl", true, false},
		{"packer-build", "packer build -machine-readable .", "packer-build.csv", false, false},
		{"packer-build-fail", "packer build -machine-readable .", "packer-build-fail.csv", false, false},
		{"packer-docker", "packer build -machine-readable .", "packer-docker.csv", false, false},
		{"packer-docker-fail", "packer build -machine-readable .", "packer-docker-fail.csv", false, false},
		{"vagrant-one", "vagrant up --provider=docker", "vagrant-up-one.txt", false, true},
		{"vagrant-one-no-output", "vagrant up --provider=docker", "vagrant-up-one.txt", true, true},
		{"plain", "./up.sh", "vagrant-up-fail.txt", false, false},
		{"plain-no-output", "./up.sh", "vagrant-up-fail.txt", true, false},
	}
	for _, tc := range cases {
		for _, tmpl := range []string{"", "auto"} {
			c, seen := cardAt(t, strings.Fields(tc.argv), Options{NoOutput: tc.noOutput, Template: tmpl}, fixture(t, tc.file))
			var got []string
			for _, r := range seen {
				b, _ := json.Marshal(r)
				got = append(got, "running "+string(b))
			}
			for _, o := range []struct {
				name string
				o    outcome
			}{{"done", done}, {"failed", failed}, {"stopped", stopped}} {
				if tc.successOnly && !o.o.success() {
					continue
				}
				v := c.view()
				b, _ := json.Marshal(c.final(o.o, v))
				got = append(got, "end-"+o.name+" "+string(b))
				n, _ := json.Marshal(c.notice(o.o, v))
				got = append(got, "notice-"+o.name+" "+string(n))
			}
			if w := want[tc.name]; strings.Join(got, "\n") != strings.Join(w, "\n") {
				t.Errorf("%s (template %q): sent\n%s\nwant\n%s", tc.name, tmpl, strings.Join(got, "\n"), strings.Join(w, "\n"))
			}
		}
	}
}

// merged is the content the server keeps after the bodies: each merged into
// the one before, a null deleting the key.
func merged(bodies ...map[string]any) map[string]any {
	out := map[string]any{}
	for _, b := range bodies {
		j, _ := json.Marshal(b)
		var m map[string]any
		_ = json.Unmarshal(j, &m)
		for k, v := range m {
			if v == nil {
				delete(out, k)
			} else {
				out[k] = v
			}
		}
	}
	return out
}

// upTo is the first n lines of a fixture.
func upTo(t *testing.T, file string, n int) []byte {
	t.Helper()
	lines := bytes.SplitAfter(fixture(t, file), []byte("\n"))
	return bytes.Join(lines[:n], nil)
}

// asJSON is m as JSON, sorted, with < and > as they are.
func asJSON(m map[string]any) string {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(m)
	return strings.TrimSuffix(b.String(), "\n")
}

// start is the content begin opens every card with on a timer: the clock
// from the command's start.
func start(c *card) map[string]any {
	first := c.running()
	if first["template"] == "countdown" {
		first["start_date"] = 1796515563
	}
	return first
}

// The steps cards the templates draw, as the server keeps them after the
// start and the update or end, next to the cards the owner picked (the
// steps options of pushward-ideas' devops-templates), where the run's output
// is the same.
func TestStepsCards(t *testing.T) {
	for name, tc := range map[string]struct {
		argv, file string
		opts       Options
		lines      int // 0: all of the fixture
		end        *outcome
		want       string
	}{
		// Plan, then Apply filled with the resources applied.
		"terraform planning": {"terraform apply -auto-approve -json", "terraform-apply.jsonl", Options{Template: "steps"}, 3, nil,
			`{"current_step":1,"icon":"terminal","state":"terraform_data.network: Plan to create","step_labels":["Plan","Apply"],"step_weights":[1,1],"template":"steps","total_steps":2}`},
		"terraform applying": {"terraform apply -auto-approve -json", "terraform-apply.jsonl", Options{Template: "steps"}, 8, nil,
			`{"current_step":2,"icon":"terminal","progress":0.3333333333333333,"state":"terraform_data.app: Creating...","step_labels":["Plan","Apply"],"step_weights":[1,1],"subtitle":"1 of 3 resources","template":"steps","total_steps":2}`},
		"terraform done": {"terraform apply -auto-approve -json", "terraform-apply.jsonl", Options{Template: "steps"}, 0, &done,
			`{"accent_color":"green","current_step":2,"icon":"checkmark.circle.fill","progress":1,"state":"Done in 4m12s","step_labels":["Plan","Apply"],"step_weights":[1,1],"subtitle":"3 of 3 resources","template":"steps","total_steps":2}`},
		"terraform failed": {"terraform apply -auto-approve -json", "terraform-apply-fail.jsonl", Options{Template: "steps"}, 0, &failed,
			`{"accent_color":"red","current_step":2,"icon":"xmark.circle.fill","progress":0.5,"state":"Failed (exit 1) after 36s","step_labels":["Plan","Apply"],"step_weights":[1,1],"subtitle":"Errored: terraform_data.app","template":"steps","total_steps":2}`},
		// Failing while planning: the Plan step, drawn whole in red.
		"terraform plan failure": {"terraform apply -json", "terraform-apply-noapprove.jsonl", Options{Template: "steps"}, 0, &failed,
			`{"accent_color":"red","current_step":1,"icon":"xmark.circle.fill","progress":1,"state":"Failed (exit 1) after 36s","step_labels":["Plan","Apply"],"step_weights":[1,1],"subtitle":"Plan file or auto-approve required: Terraform cannot ask for interactive approval when -json is set. You can either apply a saved plan file, or enable the -auto-approve option.","template":"steps","total_steps":2}`},
		"terraform stopped": {"terraform apply -auto-approve -json", "terraform-apply.jsonl", Options{Template: "steps"}, 8, &stopped,
			`{"accent_color":"#8E8E93","current_step":2,"icon":"stop.circle.fill","progress":0.3333333333333333,"state":"Stopped (SIGINT) after 3s","step_labels":["Plan","Apply"],"step_weights":[1,1],"subtitle":"terraform_data.app: Creating...","template":"steps","total_steps":2}`},
		// A plan alone applies nothing: the card ends at Plan. An apply with
		// nothing to apply ends at Apply.
		"terraform plan done": {"terraform plan -json", "terraform-plan.jsonl", Options{Template: "steps"}, 0, &done,
			`{"accent_color":"green","current_step":1,"icon":"checkmark.circle.fill","progress":1,"state":"Done in 4m12s","step_labels":["Plan","Apply"],"step_weights":[1,1],"subtitle":"Plan: 2 to add, 0 to change, 0 to destroy.","template":"steps","total_steps":2}`},
		"terraform no changes done": {"terraform apply -auto-approve -json", "terraform-apply-nochange.jsonl", Options{Template: "steps"}, 0, &done,
			`{"accent_color":"green","current_step":2,"icon":"checkmark.circle.fill","progress":1,"state":"Done in 4m12s","step_labels":["Plan","Apply"],"step_weights":[1,1],"subtitle":"Outputs: 0","template":"steps","total_steps":2}`},
		// countdown: the timer with terraform's latest message, never a bar,
		// and the timer's ends.
		"terraform countdown applying": {"terraform apply -auto-approve -json", "terraform-apply.jsonl", Options{Template: "countdown"}, 8, nil,
			`{"direction":"up","icon":"terminal","show_ruler":false,"start_date":1796515563,"state":"terraform_data.app: Creating...","template":"countdown"}`},
		"terraform countdown done": {"terraform apply -auto-approve -json", "terraform-apply.jsonl", Options{Template: "countdown"}, 0, &done,
			`{"accent_color":"green","direction":"up","icon":"checkmark.circle.fill","show_ruler":false,"start_date":1796515563,"state":"Done","subtitle":"Outputs: 0","template":"countdown"}`},
		"terraform countdown failed": {"terraform apply -auto-approve -json", "terraform-apply-fail.jsonl", Options{Template: "countdown"}, 0, &failed,
			`{"accent_color":"red","direction":"up","icon":"xmark.circle.fill","progress":1,"show_ruler":false,"state":"Failed (exit 1) after 36s","subtitle":"Errored: terraform_data.app","template":"generic"}`},
		"terraform countdown stopped": {"terraform apply -auto-approve -json", "terraform-apply.jsonl", Options{Template: "countdown"}, 8, &stopped,
			`{"accent_color":"#8E8E93","direction":"up","icon":"stop.circle.fill","progress":1,"show_ruler":false,"state":"Stopped (SIGINT) after 3s","subtitle":"terraform_data.app: Creating...","template":"generic"}`},
		// Build, Provision from the docker communicator's connect line,
		// Export from the post-processor.
		"packer building": {"packer build -machine-readable .", "packer-docker.csv", Options{Template: "steps"}, 9, nil,
			`{"current_step":1,"icon":"terminal","state":"docker.debian: Container ID: 5f0314d8200391119010b00a90f8a08b4da4c203a772a782d11c95d287b54ce5","step_labels":["Build","Provision","Export"],"template":"steps","total_steps":3}`},
		"packer provisioning": {"packer build -machine-readable .", "packer-docker.csv", Options{Template: "steps"}, 12, nil,
			`{"current_step":2,"icon":"terminal","state":"docker.debian: Installing packages","step_labels":["Build","Provision","Export"],"template":"steps","total_steps":3}`},
		"packer exporting": {"packer build -machine-readable .", "packer-docker.csv", Options{Template: "steps"}, 18, nil,
			`{"current_step":3,"icon":"terminal","state":"docker.debian: Running post-processor: (type docker-tag)","step_labels":["Build","Provision","Export"],"template":"steps","total_steps":3}`},
		"packer done": {"packer build -machine-readable .", "packer-docker.csv", Options{Template: "steps"}, 0, &done,
			`{"accent_color":"green","current_step":3,"icon":"checkmark.circle.fill","progress":1,"state":"Done in 4m12s","step_labels":["Build","Provision","Export"],"subtitle":"docker.debian: Imported Docker image: pwrt/debian:base with tags pwrt/debian:base","template":"steps","total_steps":3}`},
		"packer failed": {"packer build -machine-readable .", "packer-docker-fail.csv", Options{Template: "steps"}, 0, &failed,
			`{"accent_color":"red","current_step":2,"icon":"xmark.circle.fill","state":"Failed (exit 1) after 36s","step_labels":["Build","Provision","Export"],"subtitle":"Failed build docker.debian: Script exited with non-zero exit status: 1. Allowed exit codes are: [0]","template":"steps","total_steps":3}`},
		"packer stopped": {"packer build -machine-readable .", "packer-docker.csv", Options{Template: "steps"}, 12, &stopped,
			`{"accent_color":"#8E8E93","current_step":2,"icon":"stop.circle.fill","state":"Stopped (SIGINT) after 3s","step_labels":["Build","Provision","Export"],"subtitle":"docker.debian: Installing packages","template":"steps","total_steps":3}`},
		// The null builder has no communicator: Provision from its
		// provisioner's start; no post-processor, so Export fills on success.
		"packer null builder": {"packer build -machine-readable .", "packer-build.csv", Options{Template: "steps"}, 2, nil,
			`{"current_step":2,"icon":"terminal","state":"image.null.base: installing packages","step_labels":["Build","Provision","Export"],"template":"steps","total_steps":3}`},
		"packer null builder done": {"packer build -machine-readable .", "packer-build.csv", Options{Template: "steps"}, 0, &done,
			`{"accent_color":"green","current_step":3,"icon":"checkmark.circle.fill","progress":1,"state":"Done in 4m12s","step_labels":["Build","Provision","Export"],"subtitle":"image.null.base: Did not export anything. This is the null builder","template":"steps","total_steps":3}`},
		// SSH: packer names the communicator, then waits for the machine to
		// answer, which is still Build; Provision once it connected.
		"packer waiting for ssh": {"packer build -machine-readable .", "packer-ssh.csv", Options{Template: "steps"}, 2, nil,
			`{"current_step":1,"icon":"terminal","state":"null.ssh: Waiting for SSH to become available...","step_labels":["Build","Provision","Export"],"template":"steps","total_steps":3}`},
		"packer connected to ssh": {"packer build -machine-readable .", "packer-ssh.csv", Options{Template: "steps"}, 3, nil,
			`{"current_step":2,"icon":"terminal","state":"null.ssh: Connected to SSH!","step_labels":["Build","Provision","Export"],"template":"steps","total_steps":3}`},
		"packer ssh timeout": {"packer build -machine-readable .", "packer-ssh-fail.csv", Options{Template: "steps"}, 0, &failed,
			`{"accent_color":"red","current_step":1,"icon":"xmark.circle.fill","state":"Failed (exit 1) after 36s","step_labels":["Build","Provision","Export"],"subtitle":"Failed build null.ssh: Timeout waiting for SSH.","template":"steps","total_steps":3}`},
		// One unlabelled step per machine, auto from two machines.
		"vagrant listing": {"vagrant up --provider=docker --no-parallel", "vagrant-up-seq.txt", Options{}, 3, nil,
			`{"direction":"up","icon":"terminal","show_ruler":false,"start_date":1796515563,"state":"Bringing machine 'cache' up with 'docker' provider...","template":"countdown"}`},
		"vagrant second machine": {"vagrant up --provider=docker --no-parallel", "vagrant-up-seq.txt", Options{}, 13, nil,
			`{"current_step":2,"icon":"terminal","state":"==> db: Creating the container...","subtitle":"1 of 3 machines","template":"steps","total_steps":3}`},
		"vagrant done": {"vagrant up --provider=docker --no-parallel", "vagrant-up-seq.txt", Options{}, 0, &done,
			`{"accent_color":"green","current_step":3,"icon":"checkmark.circle.fill","progress":1,"state":"Done in 4m12s","subtitle":"3 of 3 machines","template":"steps","total_steps":3}`},
		"vagrant failed": {"vagrant up --provider=docker --no-parallel", "vagrant-up-fail.txt", Options{}, 0, &failed,
			`{"accent_color":"red","current_step":2,"icon":"xmark.circle.fill","state":"Failed (exit 1) after 36s","subtitle":"db: A Docker command executed by Vagrant didn't complete successfully!","template":"steps","total_steps":3}`},
		"vagrant stopped": {"vagrant up --provider=docker --no-parallel", "vagrant-up-seq.txt", Options{}, 13, &stopped,
			`{"accent_color":"#8E8E93","current_step":2,"icon":"stop.circle.fill","state":"Stopped (SIGINT) after 3s","subtitle":"==> db: Creating the container...","template":"steps","total_steps":3}`},
		"vagrant machine-readable": {"vagrant up --provider=docker --machine-readable", "vagrant-up-mr.csv", Options{}, 33, nil,
			`{"current_step":2,"icon":"terminal","state":"==> cache: Starting container...","subtitle":"1 of 3 machines","template":"steps","total_steps":3}`},
		"vagrant machine-readable failed": {"vagrant up --provider=docker --no-parallel --machine-readable", "vagrant-up-fail-mr.csv", Options{}, 0, &failed,
			`{"accent_color":"red","current_step":2,"icon":"xmark.circle.fill","state":"Failed (exit 1) after 36s","subtitle":"db: A Docker command executed by Vagrant didn't complete successfully!","template":"steps","total_steps":3}`},
		// Side by side without --machine-readable nothing says a machine is
		// up: the timer stays, and the failure still names the machine.
		"vagrant parallel": {"vagrant up --provider=docker", "vagrant-up-parallel.txt", Options{}, 21, nil,
			`{"direction":"up","icon":"terminal","show_ruler":false,"start_date":1796515563,"state":"db: Container created: afb762403b5b28ba","template":"countdown"}`},
		// Failing side by side, vagrant ends on one error with a part per
		// machine that failed: the card names the machine and its error.
		"vagrant parallel failed": {"vagrant up --provider=docker", "vagrant-up-fail-parallel.txt", Options{}, 0, &failed,
			`{"accent_color":"red","direction":"up","icon":"xmark.circle.fill","progress":1,"show_ruler":false,"state":"Failed (exit 1) after 36s","subtitle":"db: A Docker command executed by Vagrant didn't complete successfully!","template":"generic"}`},
		"vagrant parallel machine-readable failed": {"vagrant up --provider=docker --machine-readable", "vagrant-up-fail-parallel-mr.csv", Options{}, 0, &failed,
			`{"accent_color":"red","current_step":3,"icon":"xmark.circle.fill","state":"Failed (exit 1) after 36s","subtitle":"db: A Docker command executed by Vagrant didn't complete successfully!","template":"steps","total_steps":3}`},
		// A script that runs vagrant --machine-readable, read with --progress
		// vagrant: the CSV says so itself.
		"vagrant wrapper machine-readable": {"./up.sh", "vagrant-up-mr.csv", Options{Progress: "vagrant"}, 33, nil,
			`{"current_step":2,"icon":"terminal","state":"==> cache: Starting container...","subtitle":"1 of 3 machines","template":"steps","total_steps":3}`},
		"vagrant wrapper machine-readable done": {"./up.sh", "vagrant-up-mr.csv", Options{Progress: "vagrant", Template: "steps"}, 0, &done,
			`{"accent_color":"green","current_step":3,"icon":"checkmark.circle.fill","progress":1,"state":"Done in 4m12s","subtitle":"3 of 3 machines","template":"steps","total_steps":3}`},
		"vagrant generic": {"vagrant up --provider=docker --no-parallel", "vagrant-up-seq.txt", Options{Template: "generic"}, 13, nil,
			`{"direction":"up","icon":"terminal","progress":0.3333333333333333,"show_ruler":false,"state":"==> db: Creating the container...","subtitle":"1 of 3 machines","template":"generic"}`},
		"vagrant countdown failed": {"vagrant up --provider=docker --no-parallel", "vagrant-up-fail.txt", Options{Template: "countdown"}, 0, &failed,
			`{"accent_color":"red","direction":"up","icon":"xmark.circle.fill","progress":1,"show_ruler":false,"state":"Failed (exit 1) after 36s","subtitle":"db: A Docker command executed by Vagrant didn't complete successfully!","template":"generic"}`},
		// ansible's own text comes unprefixed before vagrant's error: the
		// card names vagrant's error, not ansible's warnings or banners.
		"vagrant ansible failed": {"vagrant up --provider=docker", "vagrant-up-ansible-fail.txt", Options{}, 0, &failed,
			`{"accent_color":"red","direction":"up","icon":"xmark.circle.fill","progress":1,"show_ruler":false,"state":"Failed (exit 1) after 36s","subtitle":"web: Ansible failed to complete successfully.","template":"generic"}`},
		"vagrant ansible stopped": {"vagrant up --provider=docker", "vagrant-up-ansible-stop.txt", Options{}, 0, &stopped,
			`{"accent_color":"#8E8E93","direction":"up","icon":"stop.circle.fill","progress":1,"show_ruler":false,"state":"Stopped (SIGINT) after 3s","subtitle":"web: [ERROR]: User interrupted execution Ansible failed to complete successfully.","template":"generic"}`},
		// Steps the user declares, one run per step on one card.
		"declared running": {"./backup.sh", "vagrant-up-one.txt", Options{Step: 1, Steps: 2, StepLabels: []string{"Archive", "Verify"}}, 2, nil,
			`{"current_step":1,"icon":"terminal","state":"==> web: Creating and configuring docker networks...","step_labels":["Archive","Verify"],"template":"steps","total_steps":2}`},
		"declared step done": {"./backup.sh", "vagrant-up-one.txt", Options{Step: 1, Steps: 2, StepLabels: []string{"Archive", "Verify"}}, 0, &done,
			`{"current_step":1,"icon":"terminal","progress":1,"state":"Archive done","step_labels":["Archive","Verify"],"subtitle":"==> web: Starting container...","template":"steps","total_steps":2}`},
		"declared last step done": {"./backup.sh", "vagrant-up-one.txt", Options{Step: 2, Steps: 2, StepLabels: []string{"Archive", "Verify"}}, 0, &done,
			`{"accent_color":"green","current_step":2,"icon":"checkmark.circle.fill","progress":1,"state":"Done","step_labels":["Archive","Verify"],"subtitle":"==> web: Starting container...","template":"steps","total_steps":2}`},
		"declared failed": {"./backup.sh", "vagrant-up-one.txt", Options{Step: 1, Steps: 2, StepLabels: []string{"Archive", "Verify"}}, 0, &failed,
			`{"accent_color":"red","current_step":1,"icon":"xmark.circle.fill","state":"Failed (exit 1) after 36s","step_labels":["Archive","Verify"],"subtitle":"==> web: Starting container...","template":"steps","total_steps":2}`},
		"declared stopped": {"./backup.sh", "vagrant-up-one.txt", Options{Step: 1, Steps: 2, StepLabels: []string{"Archive", "Verify"}}, 0, &stopped,
			`{"accent_color":"#8E8E93","current_step":1,"icon":"stop.circle.fill","state":"Stopped (SIGINT) after 3s","step_labels":["Archive","Verify"],"subtitle":"==> web: Starting container...","template":"steps","total_steps":2}`},
		"declared unlabelled step done": {"./backup.sh", "vagrant-up-one.txt", Options{Step: 2, Steps: 3}, 0, &done,
			`{"current_step":2,"icon":"terminal","progress":1,"state":"Step 2 done","subtitle":"==> web: Starting container...","template":"steps","total_steps":3}`},
		// --no-output: the steps without a line, the step's label instead.
		"terraform no output": {"terraform apply -auto-approve -json", "terraform-apply.jsonl", Options{Template: "steps", NoOutput: true}, 8, nil,
			`{"current_step":2,"icon":"terminal","progress":0.3333333333333333,"state":"Apply","step_labels":["Plan","Apply"],"step_weights":[1,1],"subtitle":"1 of 3 resources","template":"steps","total_steps":2}`},
		"vagrant no output failed": {"vagrant up --provider=docker --no-parallel", "vagrant-up-fail.txt", Options{NoOutput: true}, 0, &failed,
			`{"accent_color":"red","current_step":2,"icon":"xmark.circle.fill","state":"Failed (exit 1) after 36s","template":"steps","total_steps":3}`},
		"declared no output": {"./backup.sh", "vagrant-up-one.txt", Options{Step: 2, Steps: 2, StepLabels: []string{"Archive", "Verify"}, NoOutput: true}, 2, nil,
			`{"current_step":2,"icon":"terminal","state":"Verify","step_labels":["Archive","Verify"],"template":"steps","total_steps":2}`},
	} {
		data := fixture(t, tc.file)
		if tc.lines > 0 {
			data = upTo(t, tc.file, tc.lines)
		}
		c, _ := cardAt(t, strings.Fields(tc.argv), tc.opts, data)
		// What the card started as: the timer, unless it is steps from the
		// start.
		first := start(&card{opts: c.opts, log: func() *outputLog {
			l := newOutputLog()
			l.parse = chooseParser(c.opts.Progress, strings.Fields(tc.argv), nil)
			return l
		}()})
		last := c.running()
		if tc.end != nil {
			v := c.view()
			last = c.final(*tc.end, v)
			if c.between(*tc.end) {
				last = c.stepDone(v)
			}
		}
		if got := asJSON(merged(first, last)); got != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, tc.want)
		}
	}
}

// The steps cards the owner picked from (pushward-ideas devops-templates,
// model.ts OPTIONS: terraform, packer and vagrant steps-phases and
// steps-count) were drawn from real runs of the configurations in
// testdata/src (terraform-nodes, terraform-nodes-fail, terraform-planfail,
// packer-docker, vagrant-three, vagrant-fail). Where this version reads the
// same output, it keeps the same content, with each run's own time.
func TestStepsLikeTheOptions(t *testing.T) {
	took := func(s int, code int) *outcome { return &outcome{code: code, took: time.Duration(s) * time.Second} }
	for name, tc := range map[string]struct {
		argv, file string
		opts       Options
		lines      int
		end        *outcome
		want       string
	}{
		"terraform steps-phases done": {"terraform apply -auto-approve -json -parallelism=2", "terraform-nodes.jsonl", Options{Template: "steps"}, 0, took(36, 0),
			`{"accent_color":"green","current_step":2,"icon":"checkmark.circle.fill","progress":1,"state":"Done in 36s","step_labels":["Plan","Apply"],"step_weights":[1,1],"subtitle":"6 of 6 resources","template":"steps","total_steps":2}`},
		"terraform steps-phases failed": {"terraform apply -auto-approve -json -parallelism=2", "terraform-nodes-fail.jsonl", Options{Template: "steps"}, 0, took(36, 1),
			`{"accent_color":"red","current_step":2,"icon":"xmark.circle.fill","progress":0.8333333333333334,"state":"Failed (exit 1) after 36s","step_labels":["Plan","Apply"],"step_weights":[1,1],"subtitle":"Errored: terraform_data.node[\"worker-2\"]","template":"steps","total_steps":2}`},
		"terraform steps-phases planfail": {"terraform apply -auto-approve -json -parallelism=2", "terraform-planfail.jsonl", Options{Template: "steps"}, 0, took(0, 1),
			`{"accent_color":"red","current_step":1,"icon":"xmark.circle.fill","progress":1,"state":"Failed (exit 1) after 0s","step_labels":["Plan","Apply"],"step_weights":[1,1],"subtitle":"Reference to undeclared input variable: An input variable with the name \"size\" has not been declared. This variable can be declared with a variable \"size\" {} block.","template":"steps","total_steps":2}`},
		"packer steps-phases run": {"packer build -machine-readable .", "packer-docker.csv", Options{Template: "steps"}, 12, nil,
			`{"current_step":2,"icon":"terminal","state":"docker.debian: Installing packages","step_labels":["Build","Provision","Export"],"template":"steps","total_steps":3}`},
		"packer steps-phases failed": {"packer build -machine-readable .", "packer-docker-fail.csv", Options{Template: "steps"}, 0, took(11, 1),
			`{"accent_color":"red","current_step":2,"icon":"xmark.circle.fill","state":"Failed (exit 1) after 11s","step_labels":["Build","Provision","Export"],"subtitle":"Failed build docker.debian: Script exited with non-zero exit status: 1. Allowed exit codes are: [0]","template":"steps","total_steps":3}`},
		"vagrant steps-count run": {"vagrant up --provider=docker --no-parallel", "vagrant-up-seq.txt", Options{}, 13, nil,
			`{"current_step":2,"icon":"terminal","state":"==> db: Creating the container...","subtitle":"1 of 3 machines","template":"steps","total_steps":3}`},
		"vagrant steps-count done": {"vagrant up --provider=docker --no-parallel", "vagrant-up-seq.txt", Options{}, 0, took(3, 0),
			`{"accent_color":"green","current_step":3,"icon":"checkmark.circle.fill","progress":1,"state":"Done in 3s","subtitle":"3 of 3 machines","template":"steps","total_steps":3}`},
		"vagrant steps-count failed": {"vagrant up --provider=docker --no-parallel", "vagrant-up-fail.txt", Options{}, 0, took(3, 1),
			`{"accent_color":"red","current_step":2,"icon":"xmark.circle.fill","state":"Failed (exit 1) after 3s","subtitle":"db: A Docker command executed by Vagrant didn't complete successfully!","template":"steps","total_steps":3}`},
	} {
		data := fixture(t, tc.file)
		if tc.lines > 0 {
			data = upTo(t, tc.file, tc.lines)
		}
		argv := strings.Fields(tc.argv)
		c, _ := cardAt(t, argv, tc.opts, data)
		fresh := &card{opts: c.opts, log: newOutputLog()}
		fresh.log.parse = chooseParser(c.opts.Progress, argv, nil)
		last := c.running()
		if tc.end != nil {
			last = c.final(*tc.end, c.view())
		}
		if got := asJSON(merged(start(fresh), last)); got != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, tc.want)
		}
	}

	// terraform steps-phases mid-run: Apply filled to 4 of the 6 resources,
	// the resource that spoke last as the state.
	data := fixture(t, "terraform-nodes.jsonl")
	n := bytes.Count(data, []byte("\n"))
	for i := 1; i <= n; i++ {
		c, _ := cardAt(t, strings.Fields("terraform apply -auto-approve -json"), Options{Template: "steps"}, upTo(t, "terraform-nodes.jsonl", i))
		got := c.running()
		if got["subtitle"] != "4 of 6 resources" {
			continue
		}
		want := fmt.Sprintf(`{"current_step":2,"icon":"terminal","progress":0.6666666666666666,"state":%q,"step_labels":["Plan","Apply"],"step_weights":[1,1],"subtitle":"4 of 6 resources","template":"steps","total_steps":2}`, got["state"])
		if s, _ := got["state"].(string); !strings.HasPrefix(s, "terraform_data.node[") {
			t.Errorf("4 of 6: state %q", s)
		}
		if g := asJSON(merged(start(c), got)); g != want {
			t.Errorf("4 of 6:\n got %s\nwant %s", g, want)
		}
		return
	}
	t.Error("terraform-nodes never reached 4 of 6")
}

// Every tool with every template: the ones it cannot draw are refused before
// the command starts.
func TestCheckTemplate(t *testing.T) {
	tools := map[string]struct {
		argv     string
		progress string
	}{
		"terraform":         {"terraform apply -auto-approve -json", ""},
		"terraform no json": {"terraform apply -auto-approve", ""},
		"packer":            {"packer build -machine-readable .", ""},
		"vagrant":           {"vagrant up", ""},
		"plain":             {"./backup.sh /mnt/data", ""},
		"wrapper as packer": {"./image.sh", "packer"},
		"progress off":      {"vagrant up", "off"},
	}
	want := map[string]map[string]string{
		"terraform":         {},
		"terraform no json": {"generic": "--template generic: terraform without -json gives no count; use auto or countdown", "steps": "--template steps: terraform without -json has no steps of its own; declare them with --step N/M and --slug"},
		"packer":            {"generic": "--template generic: packer gives no count; use auto, countdown or steps"},
		"vagrant":           {},
		"plain":             {"generic": "--template generic: backup.sh gives no count; use auto or countdown", "steps": "--template steps: backup.sh has no steps of its own; declare them with --step N/M and --slug"},
		"wrapper as packer": {"generic": "--template generic: packer gives no count; use auto, countdown or steps"},
		"progress off":      {"generic": "--template generic: a run with --progress off gives no count; use auto or countdown", "steps": "--template steps: a run with --progress off has no steps of its own; declare them with --step N/M and --slug"},
	}
	for name, tool := range tools {
		for _, tmpl := range append([]string{""}, templates...) {
			for _, step := range []int{0, 1} {
				o := Options{Template: tmpl, Progress: tool.progress}
				if step > 0 {
					o.Step, o.Steps = 1, 2
				}
				got := ""
				if err := CheckTemplate(o, strings.Fields(tool.argv)); err != nil {
					got = err.Error()
				}
				w := want[name][tmpl]
				if step > 0 {
					// Declared steps draw on any tool, as steps.
					w = ""
					if tmpl == "countdown" || tmpl == "generic" {
						w = "--template " + tmpl + ": --step declares a steps card; use auto or steps"
					}
				}
				if got != w {
					t.Errorf("%s --template %q step %d: %q, want %q", name, tmpl, step, got, w)
				}
			}
		}
	}
	if err := CheckTemplate(Options{Template: "bar"}, []string{"true"}); err == nil || !strings.Contains(err.Error(), `got "bar"`) {
		t.Errorf("unknown template: %v", err)
	}
}

// A failed vagrant run names the machine and vagrant's error on the card and
// first in the notification, the last lines after it, whether its machines
// came up one after another or side by side.
func TestVagrantRunFails(t *testing.T) {
	needShell(t)
	// Run reads the environment, where VAGRANT_NO_PARALLEL set to anything
	// would make the side by side run count as one after another. Setenv
	// restores it after the test.
	t.Setenv("VAGRANT_NO_PARALLEL", "")
	if err := os.Unsetenv("VAGRANT_NO_PARALLEL"); err != nil {
		t.Fatal(err)
	}
	const docker = "db: A Docker command executed by Vagrant didn't complete successfully!"
	for _, tc := range []struct {
		file, flag string
		// steps is the template auto ends on.
		steps string
		// failure is the card's subtitle and the notification's first line,
		// last the end of the notification.
		failure, last string
	}{
		{"vagrant-up-fail.txt", "--no-parallel", "steps", docker, "Stdout:"},
		{"vagrant-up-fail-parallel.txt", "--parallel", "generic", docker, "Stdout:"},
		// The last lines are ansible's recap and vagrant's error.
		{"vagrant-up-ansible-fail.txt", "--no-parallel", "generic", "web: Ansible failed to complete successfully.",
			"web : ok=2 changed=0 unreachable=0 failed=1 skipped=0 rescued=0 ignored=0\n" +
				"Ansible failed to complete successfully. Any error output should be\nvisible above. Please fix these errors and try again."},
	} {
		vg := fakeTool(t, "vagrant", tc.file, 1)
		for _, tmpl := range []string{"auto", "countdown"} {
			f := &fakeAPI{}
			r := runWith(t, f, Options{Slug: "vg", Template: tmpl}, nil, vg, "up", "--provider=docker", tc.flag)
			if r.code != 1 || r.stdout.String() != string(fixture(t, tc.file)) {
				t.Fatalf("%s %s: exit %d printed %q", tc.file, tmpl, r.code, r.stdout)
			}
			ups := f.sent("updateActivity")
			end := content(ups[len(ups)-1])
			if end["subtitle"] != tc.failure {
				t.Errorf("%s %s: end %v", tc.file, tmpl, end)
			}
			if want := map[string]string{"auto": tc.steps, "countdown": "generic"}[tmpl]; end["template"] != want {
				t.Errorf("%s %s: end template %v", tc.file, tmpl, end["template"])
			}
			n := f.sent("createNotification")
			if len(n) != 1 {
				t.Fatalf("%s %s: %d notifications", tc.file, tmpl, len(n))
			}
			body, _ := n[0].body["body"].(string)
			if !strings.HasPrefix(body, tc.failure+"\n") || !strings.HasSuffix(body, tc.last) {
				t.Errorf("%s %s: body %q", tc.file, tmpl, body)
			}
		}
	}
}

// A declared step that worked and is not the last leaves the card up at that
// step, with no notification even with --notify always; the last one ends
// it green.
func TestDeclaredStepRuns(t *testing.T) {
	needShell(t)
	opts := Options{Slug: "release", Notify: "always", Step: 1, Steps: 2, StepLabels: []string{"Build", "Deploy"}}
	f := &fakeAPI{}
	if r := runWith(t, f, opts, nil, "sh", "-c", "echo built; exit 0"); r.code != 0 {
		t.Fatalf("exit %d", r.code)
	}
	ups := f.sent("updateActivity")
	first, last := ups[0], ups[len(ups)-1]
	if first.body["state"] != "ongoing" || content(first)["template"] != "steps" || content(first)["current_step"] != float64(1) || content(first)["start_date"] != nil {
		t.Errorf("start %v", first.body)
	}
	if _, ended := last.body["state"]; ended || content(last)["state"] != "Build done" || content(last)["current_step"] != float64(1) || content(last)["subtitle"] != "built" {
		t.Errorf("step 1 end %v", last.body)
	}
	if n := f.sent("createNotification"); len(n) != 0 {
		t.Errorf("step 1 notified: %+v", n)
	}

	opts.Step = 2
	f = &fakeAPI{}
	runWith(t, f, opts, nil, "sh", "-c", "echo deployed; exit 0")
	ups = f.sent("updateActivity")
	if end := ups[len(ups)-1]; end.body["state"] != "ended" || content(end)["state"] != "Done" || content(end)["current_step"] != float64(2) || content(end)["accent_color"] != "green" {
		t.Errorf("step 2 end %v", end.body)
	}
	if n := f.sent("createNotification"); len(n) != 1 || n[0].body["title"] != "sh: Done" {
		t.Errorf("step 2 notifications %+v", n)
	}

	// A step that fails ends the card red at that step.
	opts.Step = 1
	f = &fakeAPI{}
	runWith(t, f, opts, nil, "sh", "-c", "echo broke; exit 4")
	ups = f.sent("updateActivity")
	if end := ups[len(ups)-1]; end.body["state"] != "ended" || content(end)["current_step"] != float64(1) || content(end)["accent_color"] != "red" || outcomeOf(content(end)) != "Failed (exit 4)" {
		t.Errorf("failed step end %v", end.body)
	}
}
