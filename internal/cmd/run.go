package cmd

import (
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/mac-lucky/pushward-cli/internal/cardtext"
	"github.com/mac-lucky/pushward-cli/internal/run"
)

func newRunCmd(a *App) *cobra.Command {
	var o run.Options
	var raw bool
	var step, labels string
	c := &cobra.Command{
		Use:   "run [flags] -- <command> [<arg>...]",
		Short: "Run a command and show it as a Live Activity until it exits",
		Long: `Run a command and show it as a Live Activity until it exits: the time it
has been running, the last line of its output, and how it ended. The
command starts at once with your stdin, stdout and stderr, and pushward
exits with its exit code (128 plus the signal for one that died of a
signal). Ctrl-C, Ctrl-\, SIGTERM and SIGHUP reach the command once, from
the terminal, from a process that signals pushward (kill, timeout, an IDE)
or from one that signals every process (systemd, a process-tree killer),
and pushward waits for it to exit; a signal pushward was started with
ignored (nohup) stays ignored in the command. To tell them apart pushward
starts a helper, signal-witness, in the command's process group: a signal
it got too reached the command already. When the command dies of Ctrl-C,
SIGTERM or SIGHUP, pushward dies of the same signal once the card has
ended (macOS and Linux), so a script running it stops on Ctrl-C as it
would without pushward. With no terminal (CI, cron, a service) the command
gets a process group of its own, which a stop to pushward's group (a CI
runner's) reaches through pushward. On a terminal (macOS and Linux) the
command
writes to a terminal of its own, so colours, progress bars and prompts work
as before; in a pipe, from cron and on Windows its output goes through
unchanged.

  pushward run -- vagrant up
  pushward run --name "Nightly backup" -- ./backup.sh /mnt/data
  pushward run -- terraform apply -auto-approve -json

The card ends green on exit 0 and red otherwise, and a failure also sends a
notification with the exit code and the last lines of output (--notify
always sends one either way, never sends none). A run you stop with Ctrl-C,
Ctrl-\, SIGTERM or SIGHUP ends grey, with no notification. A failed or
stopped run's card shows how long it ran and the line it ended on.

terraform and tofu with -json, packer with -machine-readable, and vagrant
are read as they run: once terraform applies, the card shows a bar of the
resources applied out of the plan's total (data sources it reads are not
counted, and a plan alone gets no bar) and the resource being applied, and
the notification names the resources, the build or the vagrant machine
that failed, with vagrant's error. On a terminal the output of terraform,
packer, and vagrant with --machine-readable is printed as the text each
line carries, so it still reads; piped or written to a file it goes through
unchanged, so pushward run -- terraform apply -json | jq still works. --raw
passes it through on a terminal too, --raw=false prints the text into a
pipe. Packer gives no count of the steps ahead, so its card has no bar.
--progress off reads nothing, --progress terraform, packer or vagrant reads
a command auto does not recognise.

--template picks the card. auto, the default, shows what reads best for the
command: terraform's bar, one step per machine for a vagrant up of two
machines or more, and the timer for everything else. countdown is the
timer, always. generic is a bar: terraform's resources, vagrant's machines.
steps is a steps card: terraform's Plan and Apply, Apply filling with the
resources applied (a plan alone ends at Plan); packer's Build, Provision
and Export; one step per vagrant machine. vagrant can tell a machine is up
with --machine-readable, or when its machines come up one after another
(--no-parallel or VAGRANT_NO_PARALLEL, or VirtualBox and Hyper-V);
otherwise its card stays the timer. Until the output says what a card
needs (the plan's total for a bar, the machines), it is the timer. A
template the command cannot draw is refused before it starts.

Any command can be steps you declare, one pushward run per step on one card:

  pushward run --slug release --step 1/2 --step-labels Build,Deploy -- make build
  pushward run --slug release --step 2/2 --step-labels Build,Deploy -- make deploy

--step N/M needs --slug, the card the steps share, and M is at most 64;
--step-labels names the M steps, up to 32 characters each. A step that
works and is not the last leaves the card up at that step ("Build done"),
with no notification, even with --notify always; the last one ends it
green. A step that fails or is stopped ends the card at that step. A card
no next step comes to ends an hour after its last update. With
--no-output a steps card shows the step's label, or "Running", instead of
the last line.

What leaves this machine: the card's name, the last line of output on the
card and the last few lines in the notification, with values that look like
keys or passwords masked first, which catches the obvious ones, not all. Live Activities are not end-to-end encrypted; the
notification is when an encryption key is set. --no-output keeps the
output off the card and out of the notification.

Every Live Activity call counts against your quota: the free plan has 250
updates a month, and a create counts as one. A run makes at most 12 by
default (--max-updates, at least 3): the create, the start, the end, which
is always kept back, and in between an update only when what the card
shows has changed, further apart as the run goes on: --every (30s) after
the start, then 1, 2, 5, 10, 20 and 40 minutes, then every 50 minutes, the
gaps growing from --every. A terraform bar is updated when it moves by a
tenth of the total. After a 429 the card gets no more updates, and the end
is still sent once. A card whose end never arrives is ended by PushWard an
hour after its last update; one that has shown the same for 50 minutes gets
an update to keep it, from the same budget. The card is deleted 15 minutes
after it ends. When
no key is set, or PushWard is slow, down or refuses the key, the command
runs all the same and pushward prints one warning. Once the command has
exited, pushward waits up to 2 seconds for its last output, then up to 5
for a card not yet started and 10 for the end and the notification (18 at
the most); Ctrl-C cuts what is left to a second.

Flags go before the command; -- ends them.`,
		Args: checkArgs,
		RunE: func(cmd *cobra.Command, argv []string) error {
			if err := checkRunOptions(&o); err != nil {
				return err
			}
			if err := runSteps(&o, step, labels, cmd.Flags().Changed("step-labels")); err != nil {
				return err
			}
			if err := run.CheckTemplate(o, argv); err != nil {
				return usagef("%v", err)
			}
			if cmd.Flags().Changed("raw") {
				o.Raw = &raw
			}
			r := &run.Runner{Opts: o, Stdin: a.Stdin, Stdout: a.Stdout, Stderr: a.Stderr}
			if c, err := a.keyed(); err != nil {
				r.NoCard = err
			} else {
				r.Call = a.directCall(c)
			}
			code := r.Run(cmd.Context(), argv)
			if a.DieLikeCommand {
				// Returns when pushward lives on, to exit with code.
				r.Die()
			}
			if code != 0 {
				return &exitStatus{code}
			}
			return nil
		},
	}
	// Everything from the command on is its own: pushward run make -j8 needs
	// no --.
	c.Flags().SetInterspersed(false)
	c.Flags().StringVar(&o.Name, "name", "", `card name (default: the command, like "terraform apply")`)
	c.Flags().StringVar(&o.Slug, "slug", "", "activity slug, to reuse one card across runs (default: a new one each run)")
	c.Flags().BoolVar(&o.NoOutput, "no-output", false, "keep the output off the card and out of the notification: name, time and result only")
	c.Flags().StringVar(&o.Notify, "notify", "failure", "send a notification on failure, always or never")
	c.Flags().DurationVar(&o.Every, "every", run.DefaultEvery, "least time between two updates of the card, at least 5s; later gaps grow from it")
	c.Flags().IntVar(&o.MaxUpdates, "max-updates", run.DefaultMaxUpdates, "most Live Activity calls one run makes, create and end included (at least 3); each counts against the quota")
	c.Flags().StringVar(&o.Progress, "progress", "auto", "read progress from: auto, off, terraform, packer or vagrant")
	c.Flags().StringVar(&o.Template, "template", "auto", "card template: auto (what reads best for the command), countdown, generic or steps")
	c.Flags().StringVar(&step, "step", "", "this run is step N of M on the card of --slug: N/M, one run per step")
	c.Flags().StringVar(&labels, "step-labels", "", "comma-separated names of the M steps, with --step")
	c.Flags().BoolVar(&raw, "raw", false, "print terraform's JSON or packer's and vagrant's CSV unchanged instead of its text (default when stdout is not a terminal)")
	return c
}

func checkRunOptions(o *run.Options) error {
	switch o.Notify {
	case "failure", "always", "never":
	default:
		return usagef("--notify: want failure, always or never, got %q", o.Notify)
	}
	switch o.Progress {
	case "auto", "off", "terraform", "packer", "vagrant":
	default:
		return usagef("--progress: want auto, off, terraform, packer or vagrant, got %q", o.Progress)
	}
	if o.Every < run.MinEvery {
		return usagef("--every must be at least %s", run.MinEvery)
	}
	if o.MaxUpdates < run.MinMaxUpdates {
		return usagef("--max-updates must be at least %d: the create, the start and the end", run.MinMaxUpdates)
	}
	if o.Slug != "" && !slugPattern.MatchString(o.Slug) {
		return usagef("invalid slug %q: use 1-128 letters, digits, - or _, starting with a letter or digit", o.Slug)
	}
	o.Name = cardtext.Cut(o.Name, 256)
	return nil
}

// runSteps reads --step and --step-labels into o: the steps of a card that
// one run per step shares, so --step needs --slug.
func runSteps(o *run.Options, step, labels string, hasLabels bool) error {
	if step == "" {
		if hasLabels {
			return usagef("--step-labels: give --step N/M too")
		}
		return nil
	}
	n, total, err := parseStep(step)
	if err != nil || n < 1 || total < n || total > run.MaxSteps {
		return usagef("--step: want N/M with 1 <= N <= M <= %d, got %q", run.MaxSteps, step)
	}
	if o.Slug == "" {
		return usagef("--step needs --slug: the card the runs of the steps share")
	}
	o.Step, o.Steps = n, total
	if !hasLabels {
		return nil
	}
	list := splitList(labels)
	if len(list) != total {
		return usagef("--step-labels: want %d labels, one per step, got %d", total, len(list))
	}
	for i, l := range list {
		if c := utf8.RuneCountInString(l); c > run.MaxStepLabel {
			return usagef("--step-labels: label %d has %d characters, at most %d", i+1, c, run.MaxStepLabel)
		}
	}
	o.StepLabels = list
	return nil
}
