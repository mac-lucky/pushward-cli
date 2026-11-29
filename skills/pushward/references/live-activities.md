# Live Activity templates

Every template takes `--text` (the status line; code, queue and checklist cards get theirs
from the server), `--subtitle`, `--icon` (SF Symbol or `mdi:<name>`), `--color`,
`--compact-label` (up to 4 characters for the Dynamic Island's leading slot) and
`--compact-trailing-icon` or `--compact-trailing-label` for its trailing slot, and all but
approval, checklist and code take `--url`. The rest differs per template. Every `start` below carries
`--ended-ttl` for the reason in SKILL.md: ended activities otherwise count against the
account's 50 for 30 days. Fields without a flag go in with `-F content.<field>=...`
(typed) or `-f content.<field>=...` (string). Updates are merge patches: what you leave out keeps
its stored value, `null` clears it, and arrays are replaced whole.

Full field lists: https://pushward.app/docs/live-activities

## generic: one job with a fraction done

```sh
pushward activity start agent-build --name "Build api" --text Compiling --progress 0 --ended-ttl 30m
pushward activity update agent-build --progress 0.6 --text Linking --eta 2m
```

`--eta` (or `--duration`) gives the card a finish time. Add `-F content.live_progress=true` and
the device animates the bar toward it between your updates, so you can update less often.

## steps: a sequence

```sh
pushward activity start agent-deploy --name Deploy --template steps --step 1/3 --step-labels Build,Test,Ship --ended-ttl 30m
pushward activity update agent-deploy --step 2/3 --text Testing
```

`--step N/TOTAL` sets both numbers; TOTAL goes up to 64. Labels are optional and get cut short
when there are many steps.

In the compact Dynamic Island a steps card puts its ring in the leading slot and the step name,
the count or an ETA in the trailing one. The trailing slot can carry your own text or icon
instead, which needs the iOS app 1.19.1:

```sh
pushward activity update agent-deploy --compact-trailing-label PROD
```

`--compact-trailing-label` takes up to 4 characters and wins over `--compact-trailing-icon` in
the Dynamic Island when both are set; the Mac notch draws the icon either way. Both work on every
template and replace whatever it puts there, a timer's clock included; an icon name the app
cannot draw is ignored and the template's own value stays, as it does on older app builds.
`--compact-label` can take the ring's place the same way; set both and the island shows no
progress at all.

## timer: a clock the server runs

```sh
pushward activity start agent-cooldown --name "Rate limit" --template timer --duration 25m --ended-ttl 30m \
  -F content.warning_threshold=300 -f content.completion_message="Retrying now"
```

One start is enough: the server sends the warning (accent turns orange `warning_threshold`
seconds before the end) and the completion itself. The template's older name, `countdown`, is
still accepted, and responses report that one.

To show how long something has been running instead, count up:

```sh
pushward activity start agent-soak --name "Soak test" --template timer --direction up --goal 2h --ended-ttl 30m
pushward activity update agent-soak --paused true
pushward activity update agent-soak --paused false
```

It counts from now (or from `-F content.start_date=<unix seconds>`) and has no end of its own, so
nothing needs sending while it runs; end it when the work is done. `--goal` fills a ruler, then
the card turns orange and keeps counting as overtime. `--paused` works in both directions and the
paused time is left out. `--show-ruler false` hides the ruler. Counting up and pausing need the
iOS app 1.19.0; older builds show neither, so keep `--text` meaningful.

## alert: something is wrong

```sh
pushward activity start agent-prod-errors --name "Prod errors" --template alert --severity critical --ended-ttl 1h \
  --text "5xx rate 4.1%" --url https://grafana.example.com/d/api
```

`--severity` is `critical`, `warning` or `info`.

## gauge: a reading inside a range

```sh
pushward activity start agent-disk --name Disk --template gauge --value 71 --min 0 --max 100 --unit % --ended-ttl 30m
pushward activity update agent-disk --value 74
```

The server works out the bar from value, min and max.

Up to 4 `thresholds` add marks, each a `value` with an optional `color` and `label`. A single
threshold inside min..max is a target, drawn with an arrow next to the reading, so leave it out
of `--text`; two or more only mark zones on the bar, and ones outside the range are not drawn.
The marks need PushWard 1.34.0 on iOS or 1.8.0 on Android.

```sh
pushward activity update agent-disk -F 'content.thresholds=[{"value":90,"color":"red"}]'
```

## timeline: a value over time

```sh
pushward activity start agent-latency --name "p95 latency" --template timeline --unit ms -F content.value.api=182 --ended-ttl 30m
pushward activity update agent-latency -F content.value.api=240
```

`value` is an object keyed by series name, and each update adds one point; the server keeps the
history and draws the sparkline. Several series: `-F content.value.api=240 -F content.value.db=31`.

## board: up to four tiles

```sh
pushward activity start agent-queue --name Queues --template board --ended-ttl 30m \
  -F 'content.tiles[]={"label":"Pending","value":"128"}' \
  -F 'content.tiles[]={"label":"Failed","value":"3","color":"red"}'
```

Tile values are strings. Tiles are replaced on every update, so send all of them each time.

## log: the newest lines of a feed

```sh
pushward activity start agent-migrate --name "Migration" --template log --ended-ttl 30m \
  -F 'content.lines[]={"text":"copied users (41,203 rows)","level":"info"}'
```

1 to 20 lines, newest first, each with `text`, optional `level` (`info`, `warn`, `error`) and
`at` (unix seconds). The array is replaced on every update: prepend the new line and send the
whole list again, which is easiest from a file: `-F "content.lines=$(cat lines.json)"`
(`-F key=@file` would send the file as a string).

## approval: a question with 2 to 4 buttons

```sh
slug=agent-drop-table-$(date +%s)
pushward activity start "$slug" --name Cleanup --template approval --text "Drop table legacy_sessions?" \
  --option drop=Drop --option keep=Keep -f content.source=Agent --ended-ttl 15m \
  -F 'content.details[]={"label":"Rows","value":"1.2M"}' --eta 20m -f content.on_expire=keep
pushward activity wait "$slug" --timeout 9m --jq .content.answer
```

Use a new slug for every question: started again with the same buttons, an approval keeps its
previous answer. `details` adds up to two label/value rows. `--eta` puts a deadline pill on the
card, and `on_expire` names the option the server records if nobody answers by then (or
`none`); `answer.by` is `expired` in that case and `user` for a real tap, so check it before
acting on the option. Three or more options need an icon each, which `--option` cannot set, so
add them by index: `-f content.options[0].icon=trash -f content.options[1].icon=archivebox`.

## checklist: items the user ticks off

```sh
pushward activity start agent-release-prep --name "Release prep" --template checklist --ended-ttl 30m \
  -F 'content.items=[{"id":"notes","label":"Write release notes"},{"id":"tag","label":"Tag v2.4"},{"id":"post","label":"Post in #releases"}]'
pushward activity wait agent-release-prep --timeout 9m --checked '' --jq '{state: .state, done: [.content.items[] | select(.checked) | .id]}'
```

1 to 8 items, each with an `id` (up to 16 letters, digits, `-` or `_`), a `label` of up to 40
characters and an optional `checked`. The user ticks rows from the Lock Screen, the watch, the
Mac or the Android notification. The list is replaced whole on every update, like board tiles,
but an item that keeps its `id` and leaves `checked` out keeps its tick, so resending the list
does not undo what the user did; `"checked": true` ticks one from your side. The exception is
a restart: an update that sets an ended checklist back to `ongoing` starts a new run, and every
item sent without `checked` starts unticked. `activity start` sends `ongoing`, so running it
again on a list that already finished brings it back with nothing ticked. Leave `--text` and
`--progress` out: the server fills both from the count for app builds that predate the
template.

`activity wait` returns as soon as an item is ticked or unticked, or the card ends, and prints
the activity. Run it again for the next tick until `state` is `ended`, and pass the ids the
last run printed as checked (`--checked notes,tag`, or `--checked ''` for none, as in the first
wait after `start`): a tick that landed while you were busy then returns at once instead of
sitting out the whole `--timeout`.
Exit 7 means nothing changed during the wait. Once every item is checked the server ends the
card a few seconds later and the wait returns then. Waiting on a checklist needs CLI 1.14.0.

To keep a finished list on screen, send `-F content.auto_end=false` with `start` or `update`.
The server then leaves a complete list ongoing (the card reads "All done") until you run
`activity end`, or `--stale-ttl` and the usual limits end it. Such a list never reaches
`ended` by itself, so stop looping once every item is checked instead of waiting for `state`
to change: another wait on it returns only when someone unticks a row. `-F content.auto_end=null`
or `true` goes back to the default, and on a list that is already complete that ends it a few
seconds later. Leaving the key out of an update keeps what is stored.

## code: a code to type somewhere else

```sh
pushward code agent-gh-login WDJB-MJHT --name "GitHub login" --subtitle github.com/login/device \
  --qr https://github.com/login/device --until 15m --sensitive --ended-ttl 30m
```

One line of 1 to 16 characters, drawn as sent, spaces and dashes included. `--until` is the
deadline: the card counts down to it and the server ends it then, so nothing else needs
sending. `--qr` (at most 84 bytes) becomes a QR code beside the code on the Lock Screen; the
Dynamic Island, the watch and Android leave it out. `--sensitive` keeps the code off the Lock
Screen (six dots instead), the Dynamic Island, the watch and the Android lock screen (the whole
card is hidden while the phone is locked), and out of every alert, which says `--subtitle`
(else the name) instead; the app and the Mac show it. Use it for anything that signs someone
in or is private, on every run. The card has no buttons and writes its own text, so `--url` and `--text` do not apply.

Every `pushward code` run sets the code, `--qr` and `--until` afresh and clears whichever is
left out, so a new code never carries the last one's QR or deadline. On a card that exists the
rest keeps its stored value: `--sensitive` (`--sensitive=false` shows the code again),
`--subtitle`, `--icon`, `--color`, the compact flags, `--priority`, the TTLs and the name
(`--name` only names a card the run creates). Do not count on that for the privacy: a card made
anew starts from the flags of its own run only. That happens once the last one is gone
(deleted, or removed `--ended-ttl` after it ended), and another template run on the slug
clears `--sensitive` too. A new code sent then without the flag shows on the Lock Screen, and
without `--ended-ttl` the card counts against the 50 for 30 days. So repeat both on every run: `pushward code agent-gh-login NEWCODE --until 15m --sensitive --ended-ttl 30m`.
Creating the card needs a key with activities at `manage`; an `update` key only changes one
that exists, and gets 403 `activity.upsert_forbidden` otherwise. `--until` stands in for
`--eta`, and other content keys go in with `-f`/`-F`. Send a new code only when it changes:
each change is a high-priority push.
Needs CLI 1.17.0, and PushWard 1.34.0 on iOS or 1.8.0 on Android to draw it; older apps show
the code (with `--sensitive`, the subtitle or name) on a generic card.

## queue: several jobs side by side

```sh
pushward activity start agent-ci --name CI --template queue --ended-ttl 30m \
  -F 'content.rows=[{"label":"lint","status":"done"},{"label":"unit tests","progress":0.6,"value":"412/690"},{"label":"e2e","status":"pending"}]'
pushward activity update agent-ci \
  -F 'content.rows=[{"label":"lint","status":"done"},{"label":"unit tests","status":"done"},{"label":"e2e","status":"failed","value":"3 failed"}]'
```

1 to 8 rows, each with a `label` of up to 40 characters, a `status` (`active` when left out,
`pending`, `done` or `failed`), an optional `progress` from 0 to 1 and a `value` of up to 16
characters. The rows are replaced whole on every update, so send all of them. An update that
only moves progress or values is a low-priority push the phone may bunch up; a new status,
label or row goes out at once. `-f content.row_progress=ring` draws a ring beside each row
instead of a bar under it, which fits one more row, and `-f content.order=status` puts failed
rows first, then active, pending and done. Up to two buttons go under the rows: `--url` (or
`content.url_action`) and `-F 'content.secondary_url_action={"title":"Logs","url":"https://ci.example.com"}'`.
They take room on the Lock Screen, so fewer rows show there and the rest fold into "+N more".

The server fills the "1 of 3" text and the overall progress, so leave `--text` and
`--progress` out. Once every row is done it ends the card a few seconds later, or keeps it open
with `-F content.auto_end=false` as on a checklist. A failed row never counts as done, so a
queue with a failure stays until you end it: `activity end --status failure`. Same app
versions as code; older apps show the count on a generic card.

## media: a now-playing card

Cover art, a scrubber and transport buttons that call your webhooks. It is for players rather
than agent work; build the body from https://pushward.app/docs/live-activities/media and send
it with `--data @media.json`.
