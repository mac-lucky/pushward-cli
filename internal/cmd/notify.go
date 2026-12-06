package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mac-lucky/pushward-cli/internal/api"
	"github.com/mac-lucky/pushward-cli/internal/body"
)

// notificationInput holds the flags notify and schedule create share.
type notificationInput struct {
	bf        bodyFlags
	bodyText  string
	image     string
	mediaURL  string
	mediaType string
	actions   []string
	descs     []string
	meta      []string
	noPush    bool
	ack       bool
	tags      []string
	encrypt   bool
	noEncrypt bool
	// kid is the key ID build encrypted with, "" when it did not.
	kid string
}

func (n *notificationInput) register(c *cobra.Command) {
	addFields(c, notificationFields)
	c.Flags().StringVar(&n.bodyText, "body", "", "body text, or - to read it from stdin (required)")
	c.Flags().StringVar(&n.image, "image", "", "https image to attach")
	c.Flags().StringVar(&n.mediaURL, "media-url", "", "https media to attach (with --media-type)")
	c.Flags().StringVar(&n.mediaType, "media-type", "", "media type: image, video or audio")
	c.Flags().StringArrayVar(&n.actions, "action", nil, "answer button as id=Title (repeatable); makes the notification answerable")
	c.Flags().StringArrayVar(&n.descs, "action-description", nil, "line under an --action button in the PushWard app, as id=text (repeatable, up to 256 characters)")
	c.Flags().StringArrayVar(&n.meta, "meta", nil, "metadata key=value (repeatable)")
	c.Flags().BoolVar(&n.noPush, "no-push", false, "store in the inbox without pushing to devices")
	c.Flags().BoolVar(&n.ack, "ack", false, "repeat the notification until someone acknowledges it on a device or it expires")
	c.Flags().StringArrayVar(&n.tags, "tag", nil, "with --ack: tag to cancel it by (repeatable)")
	c.Flags().BoolVar(&n.encrypt, "encrypt", false, "encrypt title, subtitle, body and url, failing when no encryption key is set (the default whenever one is)")
	c.Flags().BoolVar(&n.noEncrypt, "no-encrypt", false, "send this one unencrypted even though an encryption key is set")
	n.bf.register(c)
}

func (n *notificationInput) build(a *App, cmd *cobra.Command) (map[string]any, error) {
	conv, err := collectFields(cmd, notificationFields, a.Now())
	if err != nil {
		return nil, err
	}
	if n.bodyText == "-" {
		b, _, err := body.Read("-", a.Stdin)
		if err != nil {
			return nil, usagef("--body: %v", err)
		}
		conv["body"] = strings.TrimRight(string(b), "\n")
	} else if n.bodyText != "" {
		conv["body"] = n.bodyText
	}
	switch {
	case n.image != "" && n.mediaURL != "":
		return nil, usagef("--image and --media-url are mutually exclusive")
	case n.image != "":
		conv["media"] = map[string]any{"url": n.image, "type": "image"}
	case n.mediaURL != "":
		if n.mediaType == "" {
			return nil, usagef("--media-url needs --media-type image, video or audio")
		}
		conv["media"] = map[string]any{"url": n.mediaURL, "type": n.mediaType}
	}
	var actions []any
	if len(n.actions) > 0 {
		if actions, err = buttons("action", n.actions); err != nil {
			return nil, err
		}
		conv["actions"] = actions
	}
	if err := describeActions(actions, n.descs); err != nil {
		return nil, err
	}
	if len(n.meta) > 0 {
		if conv["metadata"], err = pairMap("meta", n.meta); err != nil {
			return nil, err
		}
	}
	if n.noPush {
		conv["push"] = false
	}
	if _, ok := conv["acknowledge"]; n.ack && !ok {
		conv["acknowledge"] = map[string]any{}
	}
	if len(n.tags) > 0 {
		tags := make([]any, len(n.tags))
		for i, t := range n.tags {
			tags[i] = t
		}
		conv["tags"] = tags
	}
	b, err := n.bf.build(a, conv)
	if err != nil {
		return nil, err
	}
	if b["acknowledge"] == nil && (len(n.tags) > 0 || cmd.Flags().Changed("callback-url")) {
		return nil, usagef("--tag and --callback-url only apply with --ack")
	}
	if b["acknowledge"] != nil && b["snooze"] != nil {
		return nil, usagef("--snooze cannot be combined with --ack, which repeats the notification until someone acknowledges it")
	}
	// Checked before sealing: once title and body are sealed the server cannot
	// tell a missing url from an encrypted one and would accept it.
	if b["open_url_on_tap"] == true && (b["url"] == nil || b["url"] == "") && b["encrypted"] == nil {
		return nil, usagef("--open-url-on-tap needs --url, the link a tap opens")
	}
	// Encrypt last, so text from --data, -f and -F is sealed too.
	switch {
	case n.encrypt && n.noEncrypt:
		return nil, usagef("--encrypt and --no-encrypt are mutually exclusive")
	case !n.noEncrypt:
		if n.kid, err = a.encryptBody(b, n.encrypt); err != nil {
			return nil, err
		}
	}
	return b, nil
}

// sent describes how the notification went out, for the summary line.
func (n *notificationInput) sent() string {
	if n.kid == "" {
		return ""
	}
	return " (encrypted, key ID " + n.kid + ")"
}

// repeats describes the receipt of a notification sent with --ack, for the
// summary line.
func repeats(n map[string]any) string {
	if _, ok := n["receipt"].(map[string]any); !ok {
		return ""
	}
	return fmt.Sprintf(", repeating every %ss until acknowledged or %s", str(n, "receipt", "repeat_seconds"), shortTime(str(n, "receipt", "expires_at")))
}

// explain adds the way out to an error a configured key caused: the server
// refuses encrypted notifications from organization keys when PushWard has
// not enabled encryption for organizations.
func (n *notificationInput) explain(err error) error {
	var ae *api.Error
	if n.kid != "" && !n.encrypt && errors.As(err, &ae) && ae.Code == api.CodeEncryptionUnavailable {
		return fmt.Errorf("%w\n  an encryption key is set; pass --no-encrypt to send this one unencrypted", err)
	}
	return err
}

func newNotifyCmd(a *App) *cobra.Command {
	return notifyCommand(a, "notify", "Send a push notification")
}

func notifyCommand(a *App, use, short string) *cobra.Command {
	var in notificationInput
	var wait time.Duration
	c := &cobra.Command{
		Use:   use,
		Short: short,
		Long: `Send a push notification.

  pushward notify --title "Backup done" --body "412 GB in 38m"
  make 2>&1 | tail -20 | pushward notify --title "Build log" --body -

With --action the notification gets buttons, and --wait blocks until one is
tapped, then prints the answer (exit 7 if nobody answers in time):

  pushward notify --title "Deploy to prod?" --body "v2.4.0" \
    --action deploy=Deploy --action skip=Skip --wait 15m --jq .action_id

--action-description id=text puts a line under the button with that id in
the PushWard app. A form of several questions goes out one notification
each, all with the same --step-count and the same --step-group (a new one
for every form), and each with its own --step, so the app goes from one
question to the next in place:

  pushward notify --title "Release" --body "Which channel first?" \
    --action beta=Beta --action all=Everyone \
    --action-description 'beta=Testers only' \
    --step 1 --step-count 2 --step-group release-7f3a

With --ack it repeats until someone acknowledges it on a device or it
expires; --wait then blocks until it is acknowledged (exit 7 otherwise), and
pushward receipt follows or cancels it later:

  pushward notify --title "db-1 down" --body "Primary unreachable" \
    --level critical --ack --ack-repeat 2m --tag db-1

--snooze adds snooze actions (the device hides the notification and shows
it again after that long), and pushward notification retract takes it back
by its collapse id once it no longer applies:

  pushward notify --title "Garage door open" --body "Since 21:40" \
    --collapse-id garage-door --snooze 15m,1h`,
		Args:        checkArgs,
		Annotations: map[string]string{"operation": "createNotification"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			b, err := in.build(a, cmd)
			if err != nil {
				return err
			}
			if wait > 0 && b["actions"] == nil && b["acknowledge"] == nil {
				return usagef("--wait needs an --action to answer with, or --ack")
			}
			ctx := cmd.Context()
			resp, err := a.call(ctx, "createNotification", nil, nil, b)
			if err != nil {
				return in.explain(err)
			}
			n := decode(resp.Body)
			id := str(n, "id")
			if d := str(n, "delivery"); d != "" && d != "all" {
				a.out().Warnf("delivery %s (%s)", d, cmp.Or(str(n, "reason"), "no reason given"))
			}
			if wait <= 0 {
				return a.out().Printf(resp.Body, "sent notification %s%s%s", id, in.sent(), repeats(n))
			}
			// Any answer acknowledges, and the receipt also ends when the
			// notification expires or is canceled, so wait on that.
			if _, ok := n["receipt"].(map[string]any); ok {
				a.out().Human("sent notification %s%s%s, waiting for an acknowledgement", id, in.sent(), repeats(n))
				return a.waitReceipt(ctx, cmp.Or(str(n, "receipt", "notification_id"), id), wait)
			}
			// Actions that all carry a url are dispatched by the device and
			// never reach the server as answers.
			if str(n, "answerable") != "true" {
				return usagef("notification %s cannot be answered: --wait needs at least one --action without a url", id)
			}
			a.out().Human("sent notification %s%s, waiting for an answer", id, in.sent())
			return a.waitAnswer(ctx, id, wait)
		},
	}
	in.register(c)
	c.Flags().DurationVar(&wait, "wait", 0, "after sending, wait this long for an answer and print it")
	return c
}

func newNotificationCmd(a *App) *cobra.Command {
	c := &cobra.Command{
		Use:     "notification",
		Aliases: []string{"notifications"},
		Short:   "Send notifications, read their answers and take them back",
	}
	c.AddCommand(
		notifyCommand(a, "send", "Send a push notification (same as pushward notify)"),
		newAnswerCmd(a),
		newAnswersCmd(a),
		newRetractCmd(a),
	)
	return group(c)
}

func newAnswerCmd(a *App) *cobra.Command {
	var wait time.Duration
	c := &cobra.Command{
		Use:   "answer <id>",
		Short: "Read the answer to a notification",
		Long: `Read which action was tapped on a notification. Without --wait it prints
the current status (pending or answered). With --wait it blocks until an
answer arrives and exits 7 if none does in time.`,
		Args:        checkArgs,
		Annotations: map[string]string{"operation": "getNotificationAnswer"},
		RunE: func(cmd *cobra.Command, argv []string) error {
			return a.waitAnswer(cmd.Context(), argv[0], wait)
		},
	}
	c.Flags().DurationVar(&wait, "wait", 0, "wait this long for an answer")
	return c
}

func newRetractCmd(a *App) *cobra.Command {
	return &cobra.Command{
		Use:   "retract <collapse-id>",
		Short: "Take back the notifications sent with a collapse id",
		Long: `Remove the notifications sent with --collapse-id <collapse-id> from the
devices, once what they said is no longer true. Any of them sent with --ack
stop repeating, their receipts canceled as retracted. It prints how many
devices the retraction was sent to.

  pushward notify --title "Garage door open" --body "Since 21:40" --collapse-id garage-door
  pushward notification retract garage-door

Best effort: an app that was force-quit keeps the notification on screen
until it runs again. iPhone, iPad and Mac need PushWard 1.20 or later;
Apple Watch is not sent to. An account can retract 10 times a minute, in
bursts of up to 5.`,
		Args:        checkArgs,
		Annotations: map[string]string{"operation": "retractNotifications"},
		RunE: func(cmd *cobra.Command, argv []string) error {
			resp, err := a.call(cmd.Context(), "retractNotifications", nil, nil, map[string]any{"collapse_id": argv[0]})
			if err != nil {
				return err
			}
			return a.out().Printf(resp.Body, "retracted %s on %s", argv[0], plural(str(decode(resp.Body), "devices"), "device"))
		},
	}
}

// waitAnswer reads a notification's answer, long-polling for up to wait.
// With no wait, a pending answer is a result rather than a timeout.
func (a *App) waitAnswer(ctx context.Context, id string, wait time.Duration) error {
	var ans map[string]any
	last, err := a.poll(ctx, "getNotificationAnswer", map[string]string{"id": id}, nil, wait, nil, func(b []byte) (bool, error) {
		ans = decode(b)
		return str(ans, "status") == "answered", nil
	})
	if last == nil {
		return err
	}
	if wait <= 0 && errors.Is(err, errWaitTimeout) {
		err = nil
	}
	perr := a.out().Print(last, func(w io.Writer) error {
		if str(ans, "status") != "answered" {
			_, err := fmt.Fprintln(w, "no answer yet")
			return err
		}
		line := "answered: " + str(ans, "action_id")
		if t := str(ans, "text"); t != "" {
			line += fmt.Sprintf(" (%q)", t)
		}
		_, err := fmt.Fprintln(w, line)
		return err
	})
	return cmp.Or(perr, err)
}
