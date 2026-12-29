# pushward-cli

`pushward` is a command-line client for [PushWard](https://pushward.app): push notifications, Live Activities, home screen widgets, scheduled notifications and email, from a shell script, a cron job or CI. It covers every operation in the public API, and anything newer is reachable through `pushward api`, which sends the integration key (org commands use the org admin key, see below).

The same binary is the runtime of [pushward-action](https://github.com/mac-lucky/pushward-action) for GitHub Actions.

## Install

```sh
brew install mac-lucky/tap/pushward
```

On Windows, with [Scoop](https://scoop.sh):

```sh
scoop bucket add maclucky https://github.com/mac-lucky/scoop-bucket
scoop install maclucky/pushward
```

Or `go install github.com/mac-lucky/pushward-cli/cmd/pushward@latest`, or grab an archive from [Releases](https://github.com/mac-lucky/pushward-cli/releases). The macOS binaries in those archives are not signed, so a copy downloaded with a browser needs `xattr -d com.apple.quarantine pushward` before macOS will run it; Homebrew and `go install` never hit that. There is also an image:

```sh
docker run --rm -e PUSHWARD_API_TOKEN ghcr.io/mac-lucky/pushward-cli notify --title Hi --body There
```

## Agent skill

```sh
npx skills add mac-lucky/pushward-cli --skill pushward
```

This installs a skill for Claude Code, Codex, Cursor and other agents that read `SKILL.md` files. It teaches them which command fits "ping me when the tests pass", "ask me before you push" or "show the migration on my lock screen", and to end every Live Activity they start. The agent uses the key the CLI already has, so run `pushward auth login` yourself first. To keep it away from your other activities, start it with a key of its own limited to `agent-*` slugs; the skill has the `pushward key create` line for that, and you run it, not the agent, since its output is a new key.

## Key

Copy an integration key (`hlk_...`) from the app (Settings, Integration Key), then either export it or store it once:

```sh
export PUSHWARD_API_TOKEN=hlk_...
pushward auth login          # prompts, checks the key, writes ~/.config/pushward/config.json (0600)
pushward auth status
```

The environment variable wins over the stored key. There is no `--token` flag on purpose, so the key stays out of shell history and `ps`.

With the account's default key you can create, change, roll and revoke its other keys, for example to give each bridge or cron job its own key limited to what it needs:

```sh
pushward key list
pushward key create backup --notifications=send --activity-slugs 'backup-*' --jq .key   # prints only the new key
pushward key create alerts --activities none --notifications=send
pushward key create dashboard --activities read --widgets=read --expires 90d
pushward key update <key-id> --all-activities --widgets=write --no-expiry
pushward key roll <key-id>
pushward key revoke <key-id>
```

Each key has one level per resource: `--activities none|read|update|manage`, `--notifications=none|send|schedule`, `--widgets=none|read|write` and `--emails=none|send`. The last three take their level after `=`; on their own (or with `=true`) they mean the highest level as before (`--notifications` gives send when the default key itself can only send) and `=false` means none; next to another level flag they need a level of their own (`--activities none --notifications=send`). On create, a resource you leave out gets none, except activities, which stay at update unless you pass `--activities` (`--activities none` for a key that only sends notifications). `--activity-slugs` and `--widget-slugs` limit a key to some slugs, and `--expires` takes an RFC 3339 time, unix seconds, or a duration from now.

A new key is shown once and cannot have a permission above the default key's own. It keeps working if the default key is later revoked or rolled. Any other key gets a 403 (`integration_key.default_key_required`) from these commands.

## Notifications

```sh
pushward notify --title "Backup done" --body "412 GB in 38m"
make 2>&1 | tail -20 | pushward notify --title "Build log" --body -
pushward notify --title "Disk" --body "/data at 91%" --level time-sensitive --url https://grafana.example.com
```

Add buttons with `--action`, and `--wait` blocks until one is tapped:

```sh
answer=$(pushward notify --title "Deploy to prod?" --body v2.4.0 \
  --action deploy=Deploy --action skip=Skip --wait 15m --jq .action_id)
[ "$answer" = deploy ] && ./deploy.sh
```

Nobody answering in time exits 7. `pushward notification answer <id> --wait 5m` picks up the same answer later.

`--action-description id=text` puts a line of up to 256 characters under the button with that id: `--action beta=Beta --action-description 'beta=Testers only'`. The PushWard app and the Mac show it, Lock Screen and notification shade buttons don't, and when the push would be too big it is the first thing left out (the app's list still has it). Questions that belong together can go out as a form, one notification each: the same `--step-count` and the same `--step-group` on all of them, a new group for every form, and `--step` counting up from 1 (20 at most). The app then moves from one question to the next in place; older app versions show each one as its own notification.

`pushward notification answers` reads the answers to every notification the key sent, oldest first, after a cursor: one script can handle many questions that way. Without `--after` it only returns the current cursor. A reader that already holds a cursor keeps reading from it. A reader with no cursor yet takes one when it is set up, before it sends anything it waits on (`pushward notification answers --jq .cursor`), or else takes the `answer_cursor` of its first answerable send and keeps it; the `answer_cursor` of later sends adds nothing. Cursors are opaque and never compared. Only a send with a button to answer has an `answer_cursor`, so for any other `notify --jq .answer_cursor` prints `null`.

Other senders on the same key show up in the stream too, so keep the `id` of each send and skip answers to the rest. `--wait 10m` blocks until an answer comes in (exit 7 if none does). `--follow` keeps printing them, one JSON page per line when piped, until you stop it, and then prints the cursor to resume from on stderr. It waits out network errors, 5xx responses and rate limits, 2s at first and doubling up to 30s, with a line on stderr for each retry (none with `-q`). A key or cursor the server refuses, or a used-up quota, ends it with the usual exit code.

```sh
pushward notification answers --follow --jq '.items[] | "\(.notification_id) \(.action_id)"'
```

`--snooze 15m,1h` adds snooze actions: the device hides the notification and brings it back after that long, and nothing reaches the server. `pushward notification retract <collapse-id>` takes back what was sent with that `--collapse-id` once it no longer applies. The devices remove it and `--ack` repeats stop, but it is best effort: an app that was force-quit keeps it until it runs again. iPhone, iPad and Mac need PushWard 1.20 or later; Apple Watch is not sent to.

```sh
pushward notify --title "Garage door open" --body "Since 21:40" --collapse-id garage-door --snooze 15m,1h
pushward notification retract garage-door
```

`--open-url-on-tap true` makes a plain tap open the `--url` link instead of the notification, if the device trusts it (its host or scheme is on the app's trusted links, or link confirmation is off). Other links still open the notification first and ask there. It needs `--url` (sealed with the rest when a key is set); without one the CLI refuses to send, unless you pass a ready-made `encrypted` envelope that carries the url. App versions that predate it open the notification as before.

## Repeat until acknowledged

With `--ack`, `notify` and `schedule create` send the notification again and again until someone taps Acknowledge on one of the devices, or until it expires. It repeats every minute for an hour unless `--ack-repeat` (30s to 1h) and `--ack-expire` (1m to 3h) say otherwise, and the repeats do not count against your quota. Any other button without a url acknowledges it too.

```sh
pushward notify --title "db-1 down" --body "Primary unreachable" --level time-sensitive --ack --ack-repeat 2m --tag db-1
pushward receipt 42 --wait 10m      # acknowledged, or exit 7 once it expires
pushward receipt cancel --tag db-1  # db-1 is back: stop repeating
```

`notify --ack --wait` blocks until it is acknowledged. `pushward receipt get <id>` (or just `pushward receipt <id>`) shows who acknowledged it and when, and `receipt cancel <id>` stops one. `receipt cancel --tag` stops only what the same integration key sent. An account can have 25 repeating at once, with an organization's sends counting against the organization, and a new one sent with the same key and `--collapse-id` replaces the old one's repeats.

`--callback-url https://...` gets a POST when it is acknowledged or expires, signed like [Standard Webhooks](https://www.standardwebhooks.com/). `pushward receipt secret` prints the `whsec_` secret to check the signature with. It is derived from the integration key, nothing is stored, and rolling the key gives a new one. The app's own API tokens (`hla_`) cannot set a callback.

## Live Activities

```sh
pushward activity start deploy --name "Deploy api" --template steps --step 1/3 --step-labels Build,Test,Ship --text Building
pushward activity update deploy --step 2/3 --text Testing
pushward activity end deploy --status success
```

`activity end --status success|failure|cancelled` shows a final frame first (green check, red cross or grey stop, with the progress filled on success), holds it for `--display-time` (4s by default) and then ends the card, so the Lock Screen shows the outcome instead of a card that just vanishes. `--text`, `--icon` and `--color` override the preset. A checklist or a queue keeps its "2 of 3" count and a code card its code, which the server writes, and they end at once with the new icon and color.

All thirteen templates work. For the ones without a dedicated flag, set content fields directly:

```sh
pushward activity update ci -F content.progress=0.4 -f content.state="Compiling"
pushward activity update board --data @board.json
```

An approval card waits for a decision the same way a notification does:

```sh
pushward activity start release --template approval --text "Ship 2.4?" --option ship=Ship --option hold=Hold
pushward activity wait release --timeout 30m --jq .content.answer.option
```

On a checklist card `activity wait` returns when an item is ticked or unticked, or the card ends, and `content.items` has the ticks. Pass the ids you last saw checked with `--checked` and it returns at once if something was ticked in between. A finished list ends itself a few seconds after the last tick; send `-F content.auto_end=false` to keep it open (the card says "All done") until you run `activity end`, and stop waiting once every item is checked, because that list won't end on its own.

The timer template counts down to `--eta` or `--duration`, or with `--direction up` it shows how long something has been going. The server runs the clock, so it needs no updates in between:

```sh
pushward activity start soak --name "Soak test" --template timer --direction up --goal 2h --text Running
pushward activity update soak --paused true
```

`--goal` turns the card orange once it is passed, `--paused false` resumes, and `--show-ruler false` drops the ruler. Counting up and pausing need the iOS app 1.19.0 or later. `countdown`, the template's old name, still works and is what the API reports back.

`pushward code` shows a one-line code to type somewhere else, like a device login, with an optional QR code and a deadline the card counts down to. The server ends the card once `--until` passes, so nothing has to keep running:

```sh
pushward code gh-login WDJB-MJHT --name "GitHub login" --subtitle github.com/login/device \
  --qr https://github.com/login/device --until 15m --sensitive
```

`--sensitive` keeps the code off the Lock Screen (six dots instead), the Dynamic Island, the watch and the Android status bar, hides the whole card while an Android phone is locked, and leaves the code out of every alert, which says the subtitle (or the name) instead. Each run sets the code, `--qr` and `--until` again and clears whichever you leave out, so a new code never shows the last one's QR. While the card exists everything else stays as stored, `--sensitive` and the name included (`--name` only names a card the run creates), so the next code is a single update: `pushward code gh-login 4821-7730 --until 15m --sensitive`. Keep `--sensitive` on every run anyway: once the card ended and was removed, or another template ran on the slug, the next run makes it anew from its own flags, and a sign-in code sent without the flag then shows on the Lock Screen. Creating the card needs a key with activities at `manage`; an `update` key can only change one that exists.

A queue card lists up to 8 jobs, each `active` (the default), `pending`, `done` or `failed`, with an optional progress and a short value. Send all the rows on every update. Like a checklist it ends a few seconds after every row is done; a failed row never counts as done.

```sh
pushward activity start uploads --name Uploads --template queue \
  -F 'content.rows=[{"label":"photos.zip","status":"done"},{"label":"video.mp4","progress":0.4,"value":"12 MB/s"},{"label":"notes.txt","status":"pending"}]'
```

`-f content.row_progress=ring` draws rings instead of bars (one more row fits), and `-f content.order=status` sorts failed rows to the top. The server writes the "1 of 3" text and the progress of a queue, and the text of a code card. Code and queue need PushWard 1.34.0 on iOS or 1.8.0 on Android; older apps show a generic card.

A gauge takes up to 4 `thresholds`. A single one inside the range is a target, drawn with an arrow next to the value, so don't repeat it in `--text`; two or more just mark zones. The marks need the same app versions.

```sh
pushward activity update humidity --template gauge --value 38 --min 0 --max 100 --unit % -F 'content.thresholds=[{"value":45}]'
```

## Long commands

`pushward run` runs any command and shows it as a Live Activity until it exits: how long it has been going, the last line it printed, and at the end whether it worked. pushward's own flags go before the command, and `--` ends them.

```sh
pushward run -- vagrant up
pushward run -- terraform apply -auto-approve -json
pushward run -- tofu destroy -auto-approve -json
pushward run -- packer build -machine-readable image.pkr.hcl
pushward run --name "Provision web" -- ansible-playbook -i inventory site.yml
pushward run --name "Nightly backup" --notify always -- ./backup.sh /mnt/data
```

The command starts right away with your stdin, stdout and stderr, and pushward exits with its exit code, or 128 plus the signal number when it died of a signal, like a shell. On macOS and Linux, when the command died of Ctrl-C, SIGTERM or SIGHUP, pushward dies of the same signal once the card has ended, so a script that runs it stops on Ctrl-C as it does around the command alone, instead of going on to its next line. Ctrl-C, Ctrl-\, SIGTERM and SIGHUP reach the command once, and pushward waits for it to finish. Once matters: Terraform exits at once on a second interrupt. A stop can come from the terminal, which sends Ctrl-C to the command as well as to pushward, from a process that signals pushward alone (`kill`, `timeout -s INT`, an IDE's stop button), or from one that signals every process (systemd's default `KillMode`, a process-tree killer like Jenkins'). To tell them apart, pushward starts a small helper, `signal-witness`, in the command's process group: a signal the helper got too has reached the command already, and one it did not get was meant for pushward alone, which passes it on. A killer that reaches pushward and the command but not the helper, like a `pkill -f` pattern that both command lines match, still delivers it twice. A signal pushward was started with ignored, like the SIGHUP of `nohup pushward run -- ...`, stays ignored in the command too. Without a terminal, from CI, cron or a service, the command runs in a process group of its own, so a stop a CI runner sends the job's process group (GitLab Runner's shell executor does) reaches it through pushward, once. On a terminal (macOS and Linux) the command writes to a terminal of its own the size of yours, so colours, progress bars and a prompt like terraform's "Enter a value" work as they do without pushward. Piped, from cron or CI, and on Windows, its output goes through byte for byte, stdout and stderr each to its own stream.

The card is a timer counting up, with the last line of output as its text (escape codes and progress bar redraws taken out). It ends green on exit 0, the timer stopped at how long the run took. Otherwise it ends red with the exit code, or grey when you stopped it, as a status card with how long the run took and the line it ended on, which every app draws in that colour. A failure also sends a notification with the exit code and the last few lines; `--notify always` sends one for every run, `--notify never` for none. Each run gets a card of its own, `run-<program>-<random>`; `--slug` reuses one, `--name` renames it. The timer needs the iOS app 1.19.0 or later.

Terraform and OpenTofu with `-json`, and Packer with `-machine-readable`, get more. For Terraform the card turns into a progress bar once resources are being applied, resources applied out of the plan's total, with the resource being applied as its text, and the failure notification names the resources that errored and the error messages. Data sources Terraform reads are not counted, and `terraform plan -json` gets no bar, since it applies nothing. On a terminal you see the text of each event instead of the JSON; piped or redirected to a file, the JSON goes through unchanged, so `pushward run -- terraform apply -json | jq` keeps working. `--raw` passes it through on a terminal too, and `--raw=false` prints the text into a pipe. Packer likewise prints its usual text instead of the CSV on a terminal, and the card shows its latest message and the build that failed. Packer gives no step count, so it gets no bar. Vagrant is read too: `vagrant up` names every machine before it starts the first, so from two machines the card can count them, and a failure names the machine and the first sentence of Vagrant's error (`db: A Docker command executed by Vagrant didn't complete successfully!`) instead of the last line Vagrant printed. With `--machine-readable` its CSV is printed as text on a terminal, like Packer's. `--progress off` turns this off, and `--progress terraform`, `--progress packer` or `--progress vagrant` turns it on for a wrapper script that `auto` doesn't recognise. Lines that are not in the format go through as they are, and the card falls back to the plain one.

`--template` picks the card: `auto` (the default), `countdown`, `generic` or `steps`, the templates of `pushward activity`. `auto` shows what reads best for the command: Terraform's bar, the timer for Packer and any other command, and for a `vagrant up` of two machines or more a steps card with one step per machine. `countdown` keeps the timer whatever the command, with its latest line. `generic` is a bar: Terraform's resources, or Vagrant's machines. `steps` is a steps card: Plan and Apply for Terraform, the Apply step filling with the resources applied (a plan alone ends at Plan); Build, Provision and Export for Packer, Provision from the moment the communicator connects and Export from the first post-processor; one step per machine for Vagrant. Vagrant can tell a machine is up when its machines come up one after another (`--no-parallel` or `VAGRANT_NO_PARALLEL`, or VirtualBox and Hyper-V, which never bring them up side by side) or with `--machine-readable`; otherwise its card stays the timer. Until the output says what a card needs (the plan's total for a bar, the machines), it is the timer. A template the command can't draw, like `generic` for Packer, which gives no count, is a usage error before the command starts.

```sh
pushward run --template steps -- terraform apply -auto-approve -json
pushward run --template countdown -- terraform apply -auto-approve -json
pushward run -- vagrant up --no-parallel
```

Any other command can have steps you declare, one `pushward run` per step on one card. `--step N/M` says which step this run is, `--slug` names the card the steps share and is required with it, and `--step-labels` names the steps (as many as M, up to 32 characters each; M is at most 64):

```sh
pushward run --slug release --step 1/3 --step-labels Build,Test,Deploy -- make build
pushward run --slug release --step 2/3 --step-labels Build,Test,Deploy -- make test
pushward run --slug release --step 3/3 --step-labels Build,Test,Deploy -- make deploy
```

A step that works and isn't the last leaves the card up at that step ("Build done") and sends no notification, even with `--notify always`; the last step ends it green. A step that fails or is stopped ends the card red or grey at that step, with the failure notification as usual. If no next step comes, PushWard ends the card an hour after its last update. With `--no-output`, a steps card shows the step's label, or "Running", instead of the last line. Steps cards and bars have no clock: the elapsed time shows only on the timer.

Every Live Activity call counts against your quota: the free plan has 250 Live Activity updates a month, and creating a card counts as one. A run makes at most 12 by default, so even a long, chatty command uses a small share of the month: the create, the start, the end, which is always kept back so a card that used up its updates still ends, and in between an update only when what the card shows has changed, never one per line of output. The updates come further apart as the run goes on: 30 seconds after the start, then 1, 2, 5, 10, 20 and 40 minutes, then every 50 minutes. A Terraform bar is updated when it moves by a tenth of the total or reaches the end. `--max-updates` changes the limit (3 at the least: the create, the start and the end), and `--every` the first gap, from which the others grow (5s at the least). Once PushWard answers an update with 429, because the month's quota is spent or too many requests came at once, the card gets no more updates, and pushward still sends the end once. A card whose end never arrived, whatever the reason, is ended by PushWard an hour after its last update; a card that has shown the same for 50 minutes gets an update to keep it running, out of the same limit, so a run that has spent its updates and goes on for more than an hour after the last one sees its card ended as stale. The ended card stays on the Lock Screen for 15 minutes and is then deleted, so a busy cron job doesn't fill the account with old runs.

What leaves your machine: the card's name (the program and up to two words after it, like `terraform apply`, unless you pass `--name`), the last line of output on the card, and in the failure notification (or every one with `--notify always`) the last five finished lines and the one still being written, all with values that look like credentials masked the way the agent hooks mask them. Live Activities are not end-to-end encrypted; the notification is, when an encryption key is set. `--no-output` keeps the output off the card and out of the notification, which then carry only the name, the time and the result. With no key, or with PushWard down or refusing the key, the command runs anyway and pushward prints one warning to stderr. Once the command has exited, pushward waits up to 2 seconds for output a process it started still writes, then for PushWard: up to 5 seconds for a card it has not started yet and 10 for the end and the notification, 18 seconds at the most with a second to give up. Ctrl-C cuts what is left to a second. The GitHub Action does not take `run`: its image has none of your job's tools.

## Widgets, schedules, email

```sh
pushward widget create cpu --template gauge --min 0 --max 100 --unit % --value 12
pushward widget update cpu --value 57
pushward widget update cpu --style bold --style-for lock_screen=classic
pushward widget update rooms --density compact --density-for large=comfortable

pushward schedule create --in 2h --title "Stand up" --body Stretch
pushward schedule create --cron "0 9 * * 1-5" --tz Europe/Warsaw --title Standup --body "In 5 minutes"
pushward schedule list
pushward schedule cancel 1234 --purge

pushward email send --to ops@example.com --subject "Nightly report" --text-file report.txt
```

`--style` picks how a widget looks: `standard`, `bold` or `classic`, on any template. Leave it out and whoever has the widget picks the look in the app (standard until they do); a look you send wins over that pick. `--style-for size=look` sets one size and beats `--style` there. The sizes are `small`, `medium`, `large` and `lock_screen`, which covers every Lock Screen size (Android has none). A stat_list widget also takes a row density: `--density auto|compact|comfortable`, and `--density-for size=density` per size. Other templates refuse density with a 422.

`--segments N` cuts a progress widget's bar or a gauge widget's ring into N parts, 2 to 10 (a gauge has four quarters without it). A status widget takes up to 20 `--check label=severity`, one mark each with the severity `success`, `info`, `warning` or `critical`; the labels aren't drawn, VoiceOver and TalkBack read them and the app lists them. Give it a `--stale-after`, so a check that stops reporting doesn't stay green:

```sh
pushward widget create services --template status --severity warning --label Services --stale-after 15m \
  --check Backups=success --check DNS=success --check "Disk space=warning"
```

Other templates refuse both with a 422, and apps older than 1.34.0 on iOS or 1.8.0 on Android ignore them.

On `widget update`, `--style-for` and `--density-for` replace all the sizes stored before, so repeat the flag for each size you want to keep. `--no-style`, `--no-style-for`, `--no-density` and `--no-density-for` clear what was sent; the app's pick applies again once both the general and the per-size setting are cleared. Moving a stat_list widget to another template while it has a density stored needs `--no-density` (and `--no-density-for`) in the same update, and the same goes for `--no-segments` and `--no-checks`. `--check` replaces every stored check too. `widget create` replaces the whole widget, so running it again without these flags drops them. An unknown look, size or density gets a 422 that lists the allowed ones.

Email only goes to recipients you have verified in the app.

## Coding agents (Claude Code and Codex)

`pushward agent` runs as a Claude Code or Codex hook, so a permission prompt or a question from the agent reaches your phone while you are away from the terminal, and your answer goes back to the session.

```sh
pushward agent install claude    # hooks in ~/.claude/settings.json
pushward agent install codex     # hooks in ~/.codex/hooks.json
pushward agent status
pushward agent test              # three sample questions on one card
```

Install merges its entries next to the hooks already in the file and keeps every other key and hook, and copies the old file to `<file>.bak` first. A `.bak` that is already there is left alone, so it stays the file from before your first install; delete it to take a new one. It writes the file back with one value per line in the file's own indent, so an array or object you kept on one line is spread out (the content stays the same). Running it again changes nothing, and an entry you run through another command (`op run`, say) is left as you wrote it, timeout included; `--dry-run` prints the result instead of writing it. Codex skips a new hook until you trust it, so run `/hooks` in Codex once after installing. `pushward agent uninstall claude` (or `codex`) takes out only what install added.

On Windows the Claude Code hooks run `pushward.exe` directly, with no shell in between, which needs Claude Code 2.1.295 or later; a hook that fails there lets the tool go on to its own prompt instead of blocking it. Codex gets the path in double quotes for `cmd.exe`. If you installed the hooks on Windows with 1.8, run install again: 1.8 wrote a line for a POSIX shell, which only Claude Code under Git Bash can run, and Codex or Claude Code without Git Bash fails on it. Codex then asks you to trust the new hooks.

A permission prompt (a shell command, a file edit, an MCP tool) shows up as an approval Live Activity with Allow and Deny. Claude Code also gets Always when it has a rule to remember, the same one its own dialog would save, or This session when its suggestion only lasts until the session ends (accepting edits for the rest of it, after a file edit). Codex has no such option, because its hooks cannot set one. Codex can also have its own reviewer decide on approvals, which many sessions do by default since Codex 0.180. It asks its hooks first, so while the reviewer is on for a turn the hook sends nothing and leaves the decision to it, and what Codex still asks you itself (a managed policy can demand a person) stays in the terminal; `approvals_reviewer = "user"` in Codex's `config.toml` sends those prompts to the phone again. On Android app versions that support it, Allow and Always ask you to unlock the phone first, so someone holding it locked can only refuse; older versions keep them one tap, and Deny is always one tap. A locked iPhone asks for Face ID or the passcode before any button on the card, Deny included.

When Claude asks you questions, one card steps through them (1/3, 2/3, 3/3) and the answers go back as if you had picked them in the terminal. Android shows at most three buttons on a card, so a question's fourth option can only be picked on an iPhone or a Mac, or in the terminal. A card button holds 24 characters; when two options read the same once cut to that, the question comes as a notification instead, whose buttons hold more. A question that takes several answers stays in the terminal and you get a notification saying so: Claude Code would take the labels joined with commas, but a card answers one option per tap.

When a turn finishes you get a plain notification, and the next one from that session replaces it. A turn of Claude Code's that ends with a subagent or a workflow still running sends none, because the session goes on by itself, and with another background task running (a dev server, say) the title says so. Claude Code's background sessions (agent view) send one too when they start waiting on you. So does a plan waiting for your review, and a prompt left in the terminal while you are away: one that went to your phone and got no answer within `--max-wait`, or one the hook could not put there (PushWard refused the card and the notification, or the card with `--via card`, or a question does not fit on the card with `--via card`). A `claude -p` run gets none: Claude Code denies the prompt there instead of leaving it in a terminal. Without a key nothing can be sent, so there is no notice either. Coming back to the computer while a prompt waits on the phone hands it back without one. Claude Code tells the hook about a prompt it shows once, about 6 seconds after it asks, so a prompt that came while you were still at the desk stays silent after you leave, unless you left within those 6 seconds. Claude's own idle reminder, a minute after a turn ends, is not passed on, so a finished turn pushes once. An older install still asks for that reminder; the hook ignores it, and installing again takes it out of the matcher and adds the prompts left in the terminal. A notice stays up until a turn of that session ends while you are at the computer, within a day of the session's last notice, and then the hook takes it back off your devices (with `--notices always` the finished notice replaces it instead); one left longer than that stays. A take-back PushWard turns away (its rate limit) is tried again when the next turn ends at the computer. That is best effort: Apple Watch keeps it, so does an app that was force-quit, and iPhone, iPad and Mac need PushWard 1.20 or later.

While you are away a plan review goes to the phone too, with the start of the plan: approve it, or pick "Tell Claude what to change", which in the notification also takes what you type. Approved this way, Claude goes back to the mode it was in before the plan: in auto mode, say, it then works without asking. The dialog is not drawn until you answer, come back to the computer or `--max-wait` passes; with `--desk away` nothing watches for your return. In a [Rex](https://www.superlogical.com/rex) pane or a cmux surface the hook offers more: it reads the plan dialog's choices off the pane (as many as your Claude Code version offers, in its words, going on in auto mode among them), puts them on the card (or in a notification), and types the one you tap into the dialog. Before reading or typing anything the hook checks that the pane's foreground program is the Claude Code that ran it, so a Claude inside tmux or ssh in that pane is asked the first way, and it reads the pane again before every key. Answer in the terminal first and the card goes away. If the answer cannot go in (another dialog is up, a key did not land, no answer within `--max-wait`) the plan waits in the terminal and you get a notice instead. `--pane off` (`PUSHWARD_AGENT_PANE=off`) leaves the pane alone and asks the first way there as well; `--notices off` keeps plans in the terminal; `agent status` shows the pane it found. With these hooks installed `/plan` opens plan mode: in a wide fullscreen terminal Claude Code 2.1.346 and later can otherwise open the plan in a sidebar, which no hook hears of. If you installed the hooks before 1.23, run `pushward agent install claude` again for both.

Before it sends anything, the hook checks whether you are at the computer. On macOS and Windows it reads how long the keyboard and mouse have been idle. On Linux, and on a Mac you reach over SSH, it reads the agent's terminal instead: only a key pressed in that terminal counts, and output scrolling past does not. Used in the last 90 seconds (`--desk-idle`), and the prompt stays in the terminal with nothing sent. While a prompt waits on the phone, using the computer (on Linux and over SSH, pressing Space in the terminal; Esc would stop the agent's turn) ends the card and hands the prompt back. On Linux a `claude -p` from cron has no terminal to read, and on Windows over SSH there is nothing to read, so every prompt goes to the phone. On macOS and on a local Windows session the keyboard and mouse decide for a scheduled run too: while someone uses the computer, its prompts stay in a terminal nobody watches. While a prompt waits on the phone, Claude Code's spinner says where the question went. Claude Code 2.1.337 also draws its own dialog meanwhile; answering it there is using the computer too, so the card goes away. `--desk away` or `--desk desk` skips the check.

Claude Code also runs the permission hook for background subagents and for non-interactive `claude -p` runs, where it would otherwise deny the call on its own. While you count as away (nobody used the computer or the terminal for 90 seconds, or there is no terminal), those prompts go to the phone too and the run waits for an answer, up to `--max-wait`. To keep a script from waiting, start it as `PUSHWARD_AGENT_DESK=desk claude -p ...`: the hook then sends nothing, and the prompt is asked in the terminal or, with nobody there to ask, denied as it would be without the hook. For an unattended run that should always ask the phone, whoever sits at the computer, start it as `PUSHWARD_AGENT_DESK=away claude -p ...`.

If no device reports starting the card within 15 seconds, the same question also comes as a time-sensitive notification with buttons: iOS silently drops a Live Activity start once a phone has used up its budget for them. An account with no Apple device to start the card on gets the notification as soon as the card is up. For Claude's questions the notification has an Other field for a typed answer, each option's description shows under its button in the PushWard app (with an encryption key set it is a line of the encrypted text instead), and the questions of one ask go from one to the next in place. Whichever you answer first wins and the other one is withdrawn. A notification you answer is also taken off your other devices, best effort like the notices above. `--via notification` skips the card, `--via card` never falls back.

With no answer after `--max-wait` (25 minutes) the prompt goes back to the terminal, or is denied with `--on-timeout deny` (a plan always goes back). Every hook flag can also be set in the environment as `PUSHWARD_AGENT_<FLAG>`, for example `PUSHWARD_AGENT_ON_TIMEOUT=deny`, which leaves the command Codex trusted unchanged. To wait longer, reinstall with `pushward agent install claude --max-wait 40m`: the hook's timeout in the settings file has to grow with it. Each card is a create plus one update per question, and both count against your Live Activity quota. A card is deleted a minute after it ends, so prompts do not fill up the account's activities.

What leaves your machine: the command, file path or question is sent to PushWard as the card's text, like any other Live Activity, and activities are not end-to-end encrypted. A long command is cut in the middle, so its end (a `| sh`, say) still shows next to Allow. Values that look like credentials are replaced with `***` first: `Bearer` and `Basic` credentials, `API_KEY=...`, `"token": "..."`, `--password ...`, PushWard, GitHub, GitLab, OpenAI, Slack and AWS keys, Google access tokens and Vault tokens by their prefix, JSON Web Tokens, the password in a URL or after the colon of curl's `--user`, `aws_secret_access_key` and `aws_session_token` values, a key-like value next to a name like `token` or `secret` in a two-column table (as `vault token create` prints it), and the body of a PEM private key. That catches the obvious ones, not every secret a command can carry, so keep keys out of commands you would not show on a lock screen. The finished notice carries the first 200 characters of the agent's last message, the notice for a question that takes several answers carries that question's text, and the one for a prompt left in the terminal carries Claude Code's line about it, or says only that a prompt is waiting; the plan notice says only that a plan is waiting, and a plan that goes to the phone shows its first lines, masked the same way. With an encryption key set, the title and text of the fallback notifications and the notices are encrypted, and one PushWard refuses sealed is not sent again readable. Their buttons are not: the choices of Claude's questions go out as button labels, masked the same way, and PushWard stores those readable either way. The options' descriptions stay in the encrypted text then, a line each under the question. A question's place in a form of several (its step, the number of steps and the form's group id) is readable either way. The hook logs to stderr (or `--log <file>`) and only writes slugs, ids and statuses there, never a command, typed text, an answer URL or your key. For Codex, install only writes `hooks.json`; hooks you keep in Codex's `config.toml` are left alone, and `agent status` does not see them.

Use a personal key. A tap on Allow from any device the card reaches runs the command, so the hooks check the key before sending anything and send nothing with an organization's key, whose cards go to everyone the organization's routing reaches (`agent status` says when that is the case). A key that passes is remembered for an hour in `agent-key-check.json` in the config directory, as a SHA-256 of the API URL and the key, so the next prompts skip the check; one that fails is checked again on the next prompt. When PushWard refuses the key both a card and a notification before the check can tell which kind it is, nothing is sent either. Shares work the same way: someone you share activities with by a pattern that matches `agent-` (`a*`, say) sees your prompts and can answer them.

## Organization keys

With a key from a PushWard organization (a team account), `notify`, `schedule create`, `activity create`, `activity start`, `activity update`, `widget create` and `widget update` take `--target-groups`, `--target-tags` and `--target-members` (comma-separated group names, device tag names or user ids) to narrow who receives it. `activity update --no-target` and `widget update --no-target` clear the target again, which needs a key that reaches the whole organization. A personal key gets a 422 for the target flags.

```sh
pushward notify --title "db-1 disk at 95%" --body "Paging on-call" --target-groups oncall
pushward activity update deploy --target-tags wall
pushward widget create queue --template value --value 42 --label jobs --target-groups oncall
```

An organization widget shows up on members' home screens, and on Apple Watch (watch app and complications) from PushWard 1.18.0. Its pushes share one window per organization of at least 60 seconds, so `--push-throttle` does nothing there; updates in between are kept and arrive with the next push.

Organization email goes only to the organization's own recipients, not to the members' personal ones. They are registered through the API with an organization key that has email permission and is not limited to some groups and tags, and each one confirms the address before the first message ([pushward.app/docs/teams](https://pushward.app/docs/teams)). `pushward email recipient add` registers one (see below).

## Administering an organization

There are two kinds of key, and one person often has both. An integration key (`hlk_...`, yours or one of an organization's sending keys) is what every command sends, except `pushward org`. An org admin key (`hlo_...`) is made by an owner or admin in the PushWard console for one organization, and only `pushward org` sends it; the API refuses it everywhere else. Both live in the same config file:

```sh
pushward auth login --org        # prompts for the hlo_ key and checks it with GET /orgs
export PUSHWARD_ORG_API_TOKEN=hlo_...   # or this, which wins over the stored one
pushward auth status             # shows both keys and where each one comes from
pushward auth logout --org       # removes only the org admin key
```

A key at level read sees what a viewer sees, which leaves out invites and keys; at manage it acts as an admin. The organization comes from the key, so no command takes an org id.

```sh
pushward org get
pushward org member list
pushward org member invite ops@example.com --role member   # mailed, pending until they join
pushward org invite create --role viewer --max-uses 5 --expires-in 48h --jq .code
pushward org key create ci --activities manage --notifications schedule --target-group-ids <group-id> --jq .key
pushward org group create oncall --description "Primary on-call"
pushward org group set-members <group-id> <user-id> <user-id>
pushward org tag devices <tag-id> --add <user-id>:<device-id>
pushward org route create 'deploy-*' --applies-to both --allow-group-ids <group-id>
pushward org audit list --limit 50
pushward org billing invoice <transaction-id> --output invoice.pdf
```

Lists that come in pages (members, invites, the audit log) are read to the end unless `--limit` stops them earlier. Deletes and revokes do not ask for confirmation, except `org sso delete` below. `org key create`, `org key roll` and `org invite create` print the secret once, like `key create`.

An organization on the Enterprise plan also gets verified email domains, single sign-on to the console (OpenID Connect or SAML 2.0) and a CSV export of its audit log:

```sh
pushward org domain add example.com              # prints the TXT record to publish
pushward org domain verify example.com --wait 30m   # tries again every 15s until the record shows up (exit 7 if it never does)
pushward org domain list
pushward org sso show                            # the redirect URI, or SAML entity ID and ACS URL, to register at the provider
pushward org sso set --enabled --require-sso     # flags left out keep their stored value
pushward org sso set --client-secret-stdin < secret.txt   # rotates the OIDC client secret
pushward org sso delete                          # asks first; --yes skips that
pushward org audit export --from 2026-01-01 --to 2026-04-01   # saved under the server's file name; -o - for stdout
```

An owner sets up single sign-on, and changes its identity provider (the protocol, the OIDC issuer or client id, or the SAML entity ID, sign-in URL or signing certificates), in the PushWard console. An org admin key (`hlo_`) gets 403 for those; it can turn single sign-on on or off, change `--require-sso` and rotate the OIDC client secret. The client secret is read from stdin, never from a flag. `--from` and `--to` take a date (midnight UTC) or an RFC 3339 time; one export covers at most 366 days.

## Devices, shares and account settings

A personal integration key can also reach the account's own settings, at three more levels: devices, sharing and account, each `none`, `read` or `manage`. They are opt-in. Every key starts at none on all three, the default key too, and only the app raises them. Once the app has given the default key a level, `key create` and `key update` can pass it on with `--devices`, `--sharing` and `--account`, but no higher: asking for more gets 403 `integration_key.grant_exceeded`. A key without the level gets 403 `integration_key.permission_denied` from the commands below. With an organization key that may send email, `email recipient` manages the organization's recipients instead of yours.

```sh
pushward key create settings --activities none --devices manage --sharing read --account manage   # the default key needs these levels from the app first
pushward device list
pushward device follow <device-id> deploy backup
pushward device rename <device-id> "Desk iPad"
pushward share grant deploy --role viewer --expires-in 24h --jq .grantee.share_link.share_url
pushward share list --direction received
pushward me update --nickname Maciej
pushward me onboarding update --nudges false
pushward email recipient add ops@example.com --label "Ops inbox"
```

Some settings stay where they are. The per-source level, sounds, critical alert volume, retention and trusted links are kept on each device, so set them in the app there. Signing in, deleting the account, registering a device, purchases, billing changes and creating or revoking org admin keys happen in the apps and the console only.

## Muting

`mute` quiets one notification source or activity slug, or everything, on every device of the account. It takes the account level from the section above: read to list, manage to add and remove.

```sh
pushward mute add '*' --for 1h --label "Deploy"     # everything but critical alerts, for an hour
pushward mute add backup --applies-to notifications --mode off
pushward mute add '*' --schedule 22:00-07:00         # every night, in this machine's time zone
pushward mute add ci --schedule 09:00-17:00 --tz Europe/Warsaw
pushward mute list
pushward mute remove <mute-id>
```

The target is matched exactly. `*` covers everything except critical alerts; quote it, or the shell swaps it for the file names in the current directory. A mute on one source silences that source's critical alerts too. `--mode silent` (the default) delivers without sound, banner or screen wake and `--mode off` sends no push, but the notification lands in the app's list either way. A muted target starts no new Live Activities, and the running ones update without sound. `--applies-to` is `notifications`, `activities` or `both` (the default).

`--for` takes a duration and `--until` an RFC 3339 time; with neither, the mute stays until it is removed. A `--schedule` window that ends before it starts runs past midnight, and `--tz` defaults to this machine's zone (from `TZ` or `/etc/localtime`; pass it when neither names one). A target holds one mute per `--applies-to` with a schedule and one without. Adding another replaces that one and keeps its id, so a second `--schedule` replaces the first window and `--for` puts an end on a mute that had none. An account holds up to 100 mutes.

In a deploy script, keep `--for` as a safety net in case the script dies before it gets to the remove. Check the list first: if `*` is already muted (from the app, say), adding it again would replace that mute and the remove would end it, so leave it alone. Two deploys that run at the same time share one mute, and the first to finish ends it for both.

```sh
held=$(pushward mute list --jq 'any(.mutes[]; .target == "*" and .applies_to == "both" and .schedule == null)')
if [ "$held" = false ]; then id=$(pushward mute add '*' --for 30m --label "Deploy" --jq .id); fi
./deploy.sh
if [ -n "${id:-}" ]; then pushward mute remove "$id" || true; fi  # already gone once --for ran out
```

## End-to-end encryption

With an encryption key, `notify`, `notification send` and `schedule create` encrypt the title, subtitle, body and url on your machine (AES-256-GCM, envelope format `pw1`). PushWard stores and forwards only the sealed text, and only devices holding the key can read it. Level, actions (with their descriptions), steps, metadata and the rest of what the server needs to deliver it stay readable. Devices need PushWard 1.17.0 or later; older builds show a placeholder.

```sh
pushward e2e generate --save     # prints the key and its Key ID; import the key in the app (Settings > End-to-End Encryption)
pbpaste | pushward e2e import    # or store a key created in the app
pushward e2e key-id              # compare with the Key ID the app shows
pushward notify --title "Prod DB password rotated" --body "New one is in the vault under db/prod"
```

The key comes from `PUSHWARD_E2E_KEY`, then the config file. Once one is set, every notification is encrypted: `--no-encrypt` sends one without it, and `--encrypt` fails instead of sending in the clear when no key is set. `pushward api` never encrypts. `pushward e2e encrypt` and `pushward e2e decrypt` seal and open envelopes for other tools, and [internal/e2e/testdata/vectors-v1.json](internal/e2e/testdata/vectors-v1.json) holds the test vectors for anyone writing their own.

The sealed text has to fit a 3072-character envelope, about 2.2 KB. A longer body is refused before anything is sent; shorten it, or send it with `--no-encrypt`.

An organization key encrypts the same way, with the organization's own key in place of a personal one. An admin creates it (`pushward e2e generate`) and hands it to the members, who add it in PushWard 1.18 or later under Settings > End-to-End Encryption > Organization Keys; 1.17 shows those notifications as locked. The PushWard console never generates or stores it. If a send with an organization key fails with 422 `notification.encryption_unavailable`, PushWard has not enabled encryption for organizations: use `--no-encrypt` or leave the key out of that sender for now. Setup and one key per group: [pushward.app/docs/notifications/encryption](https://pushward.app/docs/notifications/encryption#organizations).

In the GitHub Action, pass the key from a secret as the `e2e-key` input and set `encrypt: true` next to it. A secret that does not exist, or is not passed to a pull request from a fork, comes through empty, and without `encrypt` the step would then send the text readable. With `encrypt: true`, a command that cannot encrypt fails the step too, and with a key set `api` refuses `/notifications` paths. GitHub also prints a step's inputs at the top of its log, so the `title` and `body` inputs are readable there even though the request is encrypted. For text that must stay private, write it to a file in an earlier step and pass `json: '@body.json'`.

```yaml
- uses: mac-lucky/pushward-action@v1
  with:
    token: ${{ secrets.PUSHWARD_TOKEN }}
    e2e-key: ${{ secrets.PUSHWARD_E2E_KEY }}
    encrypt: true
    json: '@body.json'
```

Upgrade note: CLI 1.3.x and earlier keep only the API URL and the integration key when `auth login` or `auth logout` rewrites the config file, so running either with an older binary (another install, an old image) deletes a stored encryption key. `pushward e2e key-id` tells you whether it is still there; `pushward e2e import` it again if not.

## Request bodies

Every write command takes the same four layers, later ones winning: `--data` (JSON literal, `@file` or `-` for stdin), the command's own flags, `-f key=value` (always a string) and `-F key=value` (typed: numbers, `true`/`false`/`null`, JSON literals, `@file`). Keys are dotted paths; `key[]` appends to an array and `key[2]` sets an index.

```sh
pushward notify --title T --body B -F push=false -f metadata.host=web-1
pushward activity update rack -F content.template=board \
  -F 'content.tiles[]={"label":"CPU","value":"12","unit":"%"}' -F 'content.tiles[]={"label":"Fans","value":"on"}'
```

## Output

On a terminal you get a short summary or a table. Piped, or with `--json`, you get the API response as JSON; `--jq` filters it and `-q` prints nothing.

```sh
pushward activity list --state ongoing --jq '.items[].slug'
pushward me --jq .live_activity_updates_used
```

Exit codes are stable, so scripts can branch on them:

| Code | Meaning |
|---|---|
| 0 | ok |
| 1 | any other error, such as a 422 validation failure |
| 2 | bad usage |
| 3 | missing, invalid or unauthorized key |
| 4 | not found |
| 5 | rate limited or out of quota |
| 6 | server error or network failure |
| 7 | `--wait` ran out, or the notification expired or was canceled before anyone acknowledged it |

Rate limits (429) and 503s are retried for up to a minute, honoring `Retry-After`. Each POST keeps one `Idempotency-Key` across its retries, so a notification sent again after a 503 still arrives once. Other server errors and network failures are only retried for reads and deletes: other writes cannot tell a repeat from a new request.

## Known limitations

`activity start` makes two calls, a create and then the first update, and both count against your Live Activity quota. The API has no single call that creates an activity with a name and shows it.

Completions: `pushward completion bash|zsh|fish|powershell`. Homebrew installs them for you.

## License

MIT
