---
name: pushward
description: Reach the user's phone through the pushward CLI - push notifications when a task finishes or gets stuck, a question with buttons that waits for their tap, a Live Activity on the Lock Screen and Dynamic Island showing progress, a home screen widget value, a scheduled reminder, or an email. Use when the user says things like "notify me when done", "ping my phone", "ask me before you deploy", "show progress on my lock screen", "remind me tomorrow", and a shell can run `pushward`. If PushWard MCP tools are connected instead, use those.
---

# PushWard CLI

`pushward` sends to the user's own devices through the PushWard API. This skill is the
part that decides what to send and when; the CLI does the HTTP, retries and waiting.

## Before the first send

```sh
pushward version
pushward auth status
```

Not installed: `brew install mac-lucky/tap/pushward`, or
`go install github.com/mac-lucky/pushward-cli/cmd/pushward@latest`. Ask before installing.
Everything below works on 1.2.0 and later; the organization target flags need 1.3.0 (1.5.0
on widgets), encryption and `--ack` need 1.4.0, and `--snooze`, `notification answers` and
`notification retract` need 1.8.0. `--open-url-on-tap` needs 1.15.0, `pushward mute` 1.16.0,
and `pushward code` and the widget flags `--segments` and `--check` 1.17.0. `pushward run` needs
1.19.0, and its `--template` and `--step` 1.20.0.

`auth status` exiting 3 means no usable key. The user has to fix that themselves, in their own
terminal: `pushward auth login` prompts for the `hlk_` integration key from the app's
Settings, or they export `PUSHWARD_API_TOKEN`. Never ask them to paste the key into the chat,
and never put it on a command line; the CLI has no token flag for that reason.

If they want the agent on a short leash, they can give it a key of its own. They run this
themselves, in the shell they start the agent from, because the output is a new secret:

```sh
export PUSHWARD_API_TOKEN=$(pushward key create agent --activities manage --activity-slugs 'agent-*' \
  --widgets=write --widget-slugs 'agent-*' --notifications=schedule --expires 90d --jq .key)
```

The variable wins over the stored key, so the agent then acts only on activities and widgets
whose slug starts with `agent-`, which is why the examples below use that prefix. Never run
`pushward key` commands yourself unless the user asks.

## Pick the surface

| The user wants | Send |
|---|---|
| to know when something finished or failed | `pushward notify` |
| to be told right away that you are blocked | `pushward notify --level time-sensitive` |
| an alert that must not go unseen (an outage, a failed backup) | `pushward notify --ack`, repeating until they acknowledge it |
| to drop a notification that no longer applies | `pushward notification retract` with its `--collapse-id` |
| to approve, pick an option, or type a reply | `pushward notify --action ...`, then `notification answer --wait`; or an approval Live Activity |
| to watch a long task move | a Live Activity: `activity start`, a few `activity update`, `activity end` |
| a code to type or show somewhere else (a device login, a pickup PIN) | `pushward code`, which counts down to `--until`; a sign-in or private code takes `--sensitive` on every run |
| a number they can glance at later (coverage, queue length, spend) | `pushward widget create` once, then `widget update` |
| a reminder later or on a repeat | `pushward schedule create --in` / `--at` / `--cron` |
| a report or log they will read at a desk | `pushward email send` (only to addresses they verified in the app) |

One notification at the end beats five along the way. Do not notify about things the user is
watching you do in the terminal right now; notify when they would otherwise have to come back
and check.

## Notifications

```sh
pushward notify --title "Tests pass on feat/login" --body "412 passed in 3m10s" -q
pushward notify --title "Blocked: migration needs a decision" --body "users.email has 31 duplicates" --level time-sensitive
tail -c 4000 summary.txt | pushward notify --title "Refactor done" --body -
pushward notify --title "Preview ready" --body "Deployed to staging" --url https://staging.example.com
```

`--open-url-on-tap` with `--url` makes a plain tap open the page instead of the notification's
detail view. The app does that only for a link it trusts (PushWard 1.31.0); any other link still
opens the detail view first.

Titles carry the news; bodies carry the one detail that matters (counts, durations, the
branch). A body holds at most 4096 characters. `--level` is `passive`, `active` (default),
`time-sensitive` or `critical`; keep `time-sensitive` for "I am stuck until you answer" and
never use `critical` unless asked. `--collapse-id` replaces an earlier notification with the
same id instead of stacking a new one, and `notification retract` takes it back off their
devices once it is no longer true:

```sh
pushward notify --title "Staging is down" --body "502 from the load balancer" --collapse-id staging-down --snooze 30m
pushward notification retract staging-down
```

Retract is best effort (an app that was force-quit keeps it on screen) and limited to 10 a
minute, so run it when the state changes, not on every check. `--snooze` adds one snooze
button per duration (1 to 3, comma-separated); the phone brings the notification back by
itself and nothing comes back to you, so there is nothing to wait for. It does not combine
with `--ack`.

## Asking and waiting

Send the question first and keep its id, then wait in steps:

```sh
id=$(pushward notify --title "Merge PR #42?" --body "CI green, 3 files changed" \
  --action merge=Merge --action 'hold=Not yet' --jq .id)
pushward notification answer "$id" --wait 9m --jq .action_id
```

Exit 0 prints the chosen action id. Exit 7 means no answer yet: run the same `notification
answer` command again, which waits on the same question and sends nothing. Keep every wait
shorter than the timeout of the tool that runs it: Claude Code kills a command after 2 minutes
unless you give it a longer timeout (10 minutes at most), so run the one above with a
10-minute timeout. A killed wait leaves you with no answer and no exit code. If they never
answer, report that as "no decision", not as a no.

Actions must not carry a URL if you want the answer back. To let them type a reply, add a
button with a text field, `-F 'actions[]={"id":"reply","title":"Reply","text_input":true}'`,
and read the reply with `--jq .text`.

`--action-description` puts a line under a button in the PushWard app (not on Lock Screen
buttons): `--action merge=Merge --action-description 'merge=Squash into main'`.
Questions that belong together, sent one after another, can be one form:
`--step 1 --step-count 3 --step-group <id>` on the first, then the same count and the same
id on the other two, the step counting up, and the app moves from one to the next in place.
Every form gets an id of its own. Both need CLI 1.22.0.

To ask several questions and act on each answer as it comes, wait on all of them at once.
Take the cursor before you send anything, keep the id of every send, then read the answers
that come after the cursor:

```sh
cursor=$(pushward notification answers --jq .cursor)
id1=$(pushward notify --title "Merge PR #42?" --body "CI green" --action merge=Merge --action 'hold=Not yet' --jq .id)
id2=$(pushward notify --title "Merge PR #43?" --body "2 files changed" --action merge=Merge --action 'hold=Not yet' --jq .id)
pushward notification answers --after "$cursor" --wait 9m --json
```

That prints `{"items": [...], "cursor": "..."}`; each item has `notification_id`, `action_id`
and `text`. The stream holds the answers to everything sent with the key, so other senders
on the same key show up in it: act only on items whose `notification_id` is one you kept
(`$id1`, `$id2`), and ignore the rest. Run it again with `--after` set to the new cursor until
every question you sent has an answer; exit 7 means nothing new came in during the wait.

A reader that already holds a cursor keeps reading from it. A reader with no cursor yet takes
one when it is set up, before it sends anything it waits on
(`pushward notification answers --jq .cursor`), or else takes the `answer_cursor` of its
first answerable send and keeps it; the `answer_cursor` of later sends adds nothing. A send
with no button to answer has no `answer_cursor` (`--jq .answer_cursor` prints `null`).
Cursors are opaque: pass them on as they are and never compare them.

For a question that should sit on the Lock Screen until answered, use an approval card. Give
every question a new slug: an approval that is started again with the same buttons keeps the
answer from last time.

```sh
slug=agent-release-ask-$(date +%s)
pushward activity start "$slug" --name Release --template approval --text "Ship 2.4 to production?" \
  --option ship=Ship --option hold=Hold --ended-ttl 15m
pushward activity wait "$slug" --timeout 9m --jq .content.answer.option
```

`activity wait` exits 7 on timeout like `notification answer`; run it again to keep waiting.
The server ends the card shortly after the tap. If you give up, `pushward activity end "$slug"`
so a stale question does not stay on the Lock Screen.

## Repeating until acknowledged

`--ack` sends the notification again (every minute by default) until someone taps Acknowledge
on one of their devices, or until it expires (after an hour by default). Keep it for alerts
that must not be missed; a finished task is not one.

```sh
id=$(pushward notify --title "Backup failed on nas-1" --body "rsync exit 23, 0 of 412 GB copied" \
  --level time-sensitive --ack --ack-repeat 5m --ack-expire 2h --tag nas-1 --jq .id)
pushward receipt get "$id" --wait 9m --jq .status
pushward receipt cancel --tag nas-1
```

`--ack-repeat` takes 30s to 1h and `--ack-expire` 1m to 3h; repeats do not use up the quota.
`--action` buttons without a url acknowledge it too, and the receipt's `action_id` says which
one was tapped. `receipt get --wait` exits 7 when the wait runs out, as `notification answer`
does, and also when the alert expired or was canceled unacknowledged (`--jq .status` tells
which). When the problem clears on its own, cancel the repeats by id
(`pushward receipt cancel 42`) or by tag; a tag reaches only what the same key sent. An
account can have 25 alerts repeating at once, an organization's sends counting against the
organization (`notification_receipt.limit_exceeded` beyond that), and a new one sent with the
same key and `--collapse-id` replaces the old one's repeats. `--callback-url` and
`pushward receipt secret` are for the user's own webhook receivers.

## Progress on the Lock Screen

```sh
pushward activity start agent-auth-refactor --name "Auth refactor" --template steps \
  --step 1/4 --step-labels Plan,Edit,Test,Commit --text Planning --stale-ttl 2h --ended-ttl 30m
pushward activity update agent-auth-refactor --step 3/4 --text "Running 412 tests"
pushward activity end agent-auth-refactor --status success --text "Merged as 3f2c1a9"
```

- Make the slug from the task (`agent-<repo>-<task>`), so a retry updates the same card
  instead of starting a second one. Slugs take letters, digits, `-` and `_`, up to 128, so
  turn `feat/login` into `feat-login`. Starting an existing slug restarts it.
- Always pass `--ended-ttl` to `activity start`. An account holds 50 activities and an ended
  one counts for 30 days unless `--ended-ttl` deletes it sooner; one card per task fills that
  in a few weeks, and then every integration on the account gets `activity.limit_exceeded`.
- Always end what you start: `--status success`, `failure` or `cancelled`, including when
  you hit an error or the user stops you. A forgotten activity sits on their Lock Screen until
  `--stale-ttl` ends it, which is why you set one. `activity end` is safe to run again: on an
  activity that already ended it does nothing and exits 0.
- `end --status` shows a final frame (green check, red cross, grey stop) for 4 seconds before
  ending, so the last thing on screen is the outcome. A checklist (from CLI 1.14.0), a queue
  and a code card (from 1.17.0) end at once, without that frame; the server keeps their count
  or code either way.
- Update on milestones, not on every log line. Each update is a push, free accounts have a
  monthly update allowance (`pushward me` prints usage), and `activity start` costs two.
- Use `generic` with `--progress 0.4` for one long job with a known fraction, `steps` for a
  sequence, `queue` for several jobs running side by side. The other templates and their
  fields: [references/live-activities.md](references/live-activities.md).
- A long command the user asked you to run (a build, `terraform apply -json`, `vagrant up`) can
  show itself instead: `pushward run` runs it with a card until it exits and keeps its exit
  code. It picks the card for the tool; `--template steps` gives Terraform Plan and Apply, Packer
  Build, Provision and Export. A sequence of commands becomes steps on one card, one run each:

```sh
pushward run --slug agent-release --step 1/2 --step-labels Build,Deploy -- make build
pushward run --slug agent-release --step 2/2 --step-labels Build,Deploy -- make deploy
```

## Widgets, schedules, email

```sh
pushward widget create agent-coverage --name Coverage --template progress --value 0.81 --label api
pushward widget update agent-coverage --value 0.84

pushward schedule create --in 2h --title "Check the canary" --body "Error rate after the 14:00 deploy"
pushward schedule create --cron "0 9 * * 1-5" --tz Europe/Warsaw --title Standup --body "In 5 minutes"
pushward schedule list
pushward schedule cancel <id> --purge

pushward email send --to ops@example.com --subject "Nightly report" --text-file report.txt
```

For a daily count over weeks (commits, builds, failed jobs), the `heatmap` template draws a
calendar grid:

```sh
pushward widget create agent-commits --name Commits --template heatmap --label commits \
  -F 'content.cells=[4,0,null,7,2,0,11,3,5,null,1,6,0,2]'
```

`cells` holds 7 to 154 raw daily values, oldest first; the last one is today (or the day of
`-F content.end_date=<RFC 3339>`). Send the numbers, not levels: the app shades them from
`--min` and `--max`, or from 0 and the largest value. `null` is a day with no data and draws
an empty cell, unlike `0`. The array is replaced whole, so every update carries all the days.
iPhone, watch and Mac builds older than 1.6.0 are not sent the widget at all; later builds
that predate the template, and every Android build that does not know it, show an "update
the app" placeholder.

For a few things that are each fine or not (backups, DNS, disk), a status widget draws one
mark per check:

```sh
pushward widget create agent-health --name Health --template status --severity warning --label Services \
  --stale-after 30m --check Backups=success --check DNS=success --check "Disk space=warning"
```

Each `--check` is `label=severity`: up to 20, the label at most 32 characters (VoiceOver and
TalkBack read it and the app lists it; the widget draws only the mark) and the severity
`success`, `info`, `warning` or `critical`, in lowercase. On `widget update` the checks you
send replace all the stored ones. Set `--stale-after` with checks, so a source that stops
reporting shows as stale instead of green. `--segments` (2 to 10) cuts a progress widget's bar
or a gauge widget's ring into equal parts. A widget holding either moves to another template
only with `--no-checks` or `--no-segments` in the same update. Apps older than PushWard 1.34.0
on iOS or 1.8.0 on Android ignore both.

A scheduled notification is held by the server, so nothing needs to keep running. Cron
sends must be at least 15 minutes apart, and an account can have 25 pending. Keep the `id`
from the create output if you may need to cancel it.

## Organization keys

With a key from a PushWard organization (a team account), sends go to the members' devices
that the organization's routing rules allow. These flags need CLI 1.3.0 (1.5.0 on widgets)
and narrow that further, by group name, device tag name or member user id:

```sh
pushward notify --title "db-1 disk at 95%" --body "Paging on-call" --level time-sensitive --target-groups oncall
pushward activity start agent-deploy-api --name "Deploy api" --text Building --target-tags wall
pushward activity update agent-deploy-api --target-groups oncall,sre
pushward activity update agent-deploy-api --no-target
pushward widget create agent-queue --name Queue --template value --value 42 --label jobs --target-groups oncall
```

`notify`, `schedule create`, `activity create`, `activity start`, `activity update`,
`widget create` and `widget update` take `--target-groups`, `--target-tags` and
`--target-members`. On an update the new target replaces the stored one and `--no-target`
sends the activity or widget back to everyone the rules allow; devices that lose an activity
end it, devices that gain it start it. A key the admins limited to some groups and tags must
stay inside them (403 otherwise) and only sees activities and widgets sent inside them:
anything else answers 404. A personal key gets 422 for any target.

Organization widgets show on members' home screens, and on Apple Watch from PushWard 1.18.0.
All of an organization's widgets share one push window of at least 60 seconds, so
`--push-throttle` is ignored and updating more than once a minute buys nothing.

`email send` with an organization key only reaches addresses the organization registered
and the recipient confirmed. `pushward email recipient add` registers a new one (see
below).

## Administering an organization

Only when the user asks to change their organization: members, invites, its sending keys,
groups, tags, routing rules, device tags, the audit log or billing. `pushward org` sends the
org admin key (`hlo_`), which an owner or admin makes in the PushWard console, and never the
`hlk_` key the rest of this skill uses. Exit 3 with "no org admin key" means the user has to
run `pushward auth login --org` in their own terminal or export `PUSHWARD_ORG_API_TOKEN`;
never ask for the key in the chat. The organization comes from the key, so there is no org
flag.

```sh
pushward org get
pushward org member list --jq '.items[] | {user_id, role}'
pushward org member invite ops@example.com --role member
pushward org member update <user-id> --role viewer
pushward org group set-members <group-id> <user-id> <user-id>
pushward org route list
pushward org audit list --limit 20
```

A read-level key sees what a viewer sees; invites, keys and every change need manage (403
otherwise). Lists in pages (members, invites, audit) come back whole unless `--limit` cuts
them. Removing, revoking and deleting happen at once with no prompt, so say what will go and
wait for the user's yes first. `org key create`, `org key roll` and `org invite create` print a secret once: run them
only when asked, and pass it straight to where the user wants it with `--jq .key` or
`--jq .code`. `org member invite` mails the code instead and prints none.

On the Enterprise plan (403 `org.enterprise_required` otherwise) the same key reaches the
verified email domains, single sign-on and the audit log export (needs CLI 1.12.0):

```sh
pushward org domain add example.com
pushward org domain verify example.com --wait 30m
pushward org sso show
pushward org sso set --enabled --require-sso
pushward org audit export --from 2026-01-01 --to 2026-04-01 -o audit.csv
```

`org domain add` prints the TXT record the user has to publish in their DNS; `--wait` keeps
checking every 15s while it is not visible yet. `org sso set` with `--client-secret-stdin`
reads an OIDC client secret: let the user run that one themselves. Setting single sign-on up
or changing its identity provider takes an owner, so a 403 there means the user does it in
the console. `org sso delete` asks first unless `--yes`.

## Devices, shares and settings

With a key at the devices, sharing or account level (each none, read or manage), the CLI
reaches the account's own setup. These levels are opt-in: every key starts at none on them,
the default key too, and only the PushWard app raises them. `pushward key create` and
`pushward key update` take `--devices`, `--sharing` and `--account`, but the default key
hands out no more than the app gave it (403 `integration_key.grant_exceeded`). Without the
level the commands below get 403 `integration_key.permission_denied`. On either 403, ask the
user to raise the level for that key in the app; another key or level will not get past it.

```sh
pushward device list
pushward device follows <device-id>
pushward device follow <device-id> agent-deploy-api
pushward share list --direction received
pushward share grant agent-deploy-api --role viewer --expires-in 24h --jq .grantee.share_link.share_url
pushward me update --nickname Maciej
pushward email recipient add ops@example.com --label "Ops inbox"
```

A new email recipient gets a confirmation link and can be mailed only once it is confirmed
(`pushward email recipient list` shows the status). With an organization key that may send
email, the same commands add and list the organization's recipients, so run
`pushward email recipient add` for a new one instead of sending the user to the docs.
Some things are not in the CLI: the
per-source level, sounds, critical alert volume, retention and trusted links live on each
device, and sign-in, account deletion, registering a device, purchases, billing changes and
org admin keys stay in the apps and the console. Send the user there for those.

The account level also covers mutes, which quiet a source or activity slug (or `'*'`, all but
critical alerts) on all of the user's devices. Mute only when they ask, and give the mute an
end unless they want it kept:

```sh
pushward mute add '*' --for 1h --label "Deploy"
pushward mute list
pushward mute remove <mute-id>
```

Quote `'*'` so the shell does not expand it. A muted notification still lands in the app's
list, just without sound (`--mode off` sends no push at all), and a muted slug starts no new
Live Activity, so do not mute something the user is waiting to hear about.

Run `pushward mute list` before adding. A target holds one mute per `--applies-to` with a
schedule and one without, and `pushward mute add` replaces that one under the same id. If the
user already muted it, adding again changes their mute, and removing the id you got back ends
it, so leave a mute you did not add in place.

## Encrypted notifications

When the user has set up an encryption key (`pushward e2e key-id` exits 0), `notify`,
`notification send` and `schedule create` encrypt the title, subtitle, body and url before
sending, with no change to how you call them. Only their devices holding the key can read that text. Level, actions,
metadata, thread, source and target stay readable to the server and to Apple, so never put a
secret in those. Encrypted text has room for about 2,200 bytes in total, much less than the
4096 a plain body can take.

```sh
pushward e2e key-id
pushward notify --title "Prod DB password rotated" --body "New one is in the vault under db/prod" --encrypt
```

`--encrypt` makes the send fail when no key is set rather than go out readable; use it when the
user asked for encryption. `--no-encrypt` sends one in the clear. With an organization key
the key set up is the organization's, and members read the text once they add it in PushWard
1.18 or later. A 422 `notification.encryption_unavailable` there means PushWard has not
enabled encryption for organizations: tell the user rather than resending with `--no-encrypt`
on your own. Leave `pushward e2e generate` and `pushward e2e import` to the user: they print
or take the key itself. `pushward api` never encrypts. Needs CLI 1.4.0.

## Prompts from Claude Code and Codex

`pushward agent` is a hook, not something to call during a task: once the user installs it,
their Claude Code or Codex permission prompts and Claude's questions go to their phone as an
approval card while they are away from the terminal, and the answer comes back to the
session. If the user asks for that, these are the commands; they run them, or you do when
asked to:

```sh
pushward agent install claude
pushward agent install codex
pushward agent status
pushward agent test
pushward agent uninstall claude
```

Install keeps the other hooks in the settings file and writes a `.bak` copy first. After
`pushward agent install codex`, tell the user to trust the new hooks once with `/hooks` in
Codex. `pushward agent status` shows whether the key works, whether the user counts as at
the desk right now (the keyboard and mouse on macOS and Windows, the agent's terminal on
Linux and on a Mac over SSH), and which hooks are in place. The hooks need a personal key:
with an organization's key they send nothing, because other members would get the card and
could answer it. Never run `pushward agent hook` yourself: the agent runs it with a JSON
prompt on stdin. Needs CLI 1.8.0; reading the terminal on Linux and over SSH, Windows (with
Claude Code 2.1.295 or later) and the plan review notice need CLI 1.9.0.

With the hook installed in Claude Code, a question you ask with AskUserQuestion already reaches
their phone when they are away, so it needs no `notify --action` of its own. From CLI 1.9.0 a
plan you present for review sends a notice the same way, and from CLI 1.23.0 they can approve it or
send it back with changes from the phone. From CLI 1.11.0 the hook takes its
own notices back off their devices once a turn ends with them at the desk, so they need no
`notification retract` from you.

## Reading output

Piped, every command prints the API response as JSON; on a terminal it prints a summary. Some
agent shells look like a terminal, so pass `--jq <expr>` or `--json` whenever you parse the
output. `-q` prints nothing. The `--jq` expression is checked before the request goes out.

| Exit | Meaning |
|---|---|
| 0 | ok |
| 1 | other error, for example a 422 validation failure or a full account |
| 2 | bad usage |
| 3 | the key is missing or invalid, or it may not do this (a 403) |
| 4 | not found |
| 5 | rate limited or out of quota |
| 6 | server error or network failure |
| 7 | a wait ran out, or an alert sent with `--ack` ended unacknowledged |

On exit 3, read the error code on stderr before asking the user to log in again: a slug
outside the key's `agent-*` limit or a missing permission gives a 403 with its own code.

429s and 503s are already retried for up to a minute. Do not wrap a send in your own retry
loop: a POST that failed with exit 6 may still have delivered, and a second try sends the
notification twice.

Anything without a dedicated flag goes in with `-f key=value` (string), `-F key=value` (typed:
numbers, booleans, null, JSON) or `--data` (a JSON body, `@file` or `-`). `--data` is applied
first, then the command's own flags, then `-f`, then `-F`; later ones win. `-F key=@file` reads
the file as a string; for JSON from a file use `-F "key=$(cat file.json)"` or `--data @file`.
`pushward api <path>` reaches endpoints that have no command yet, and
`pushward <command> --help` is the reference for every flag.
