package cmd

import (
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/mac-lucky/pushward-cli/internal/body"
)

func newWidgetCmd(a *App) *cobra.Command {
	c := &cobra.Command{
		Use:     "widget",
		Aliases: []string{"widgets"},
		Short:   "Create and update home screen widgets",
		Long: `Widgets are home screen and Lock Screen widgets fed by the API.

  pushward widget create coverage --name Coverage --template progress --value 0.81 --label api
  pushward widget update coverage --value 0.84`,
	}
	c.AddCommand(newWidgetListCmd(a), newWidgetGetCmd(a), newWidgetCreateCmd(a), newWidgetUpdateCmd(a), newWidgetDeleteCmd(a))
	return group(c)
}

func newWidgetListCmd(a *App) *cobra.Command {
	return &cobra.Command{
		Use:         "list",
		Short:       "List widgets",
		Args:        checkArgs,
		Annotations: map[string]string{"operation": "listWidgets"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			resp, err := a.call(cmd.Context(), "listWidgets", nil, nil, nil)
			if err != nil {
				return err
			}
			return a.out().Items(resp.Body, []string{"SLUG", "TEMPLATE", "NAME", "VALUE", "UPDATED"}, func(it map[string]any) []string {
				return []string{str(it, "slug"), str(it, "content", "template"), str(it, "name"), str(it, "content", "value"), shortTime(str(it, "updated_at"))}
			})
		},
	}
}

func newWidgetGetCmd(a *App) *cobra.Command {
	return &cobra.Command{
		Use:         "get <slug>",
		Short:       "Show one widget",
		Args:        checkArgs,
		Annotations: map[string]string{"operation": "getWidget"},
		RunE: func(cmd *cobra.Command, argv []string) error {
			resp, err := a.call(cmd.Context(), "getWidget", map[string]string{"slug": argv[0]}, nil, nil)
			if err != nil {
				return err
			}
			return a.out().Print(resp.Body, nil)
		},
	}
}

func newWidgetCreateCmd(a *App) *cobra.Command {
	var bf bodyFlags
	c := &cobra.Command{
		Use:         "create <slug>",
		Short:       "Create a widget",
		Args:        checkArgs,
		Annotations: map[string]string{"operation": "createWidget"},
		RunE: func(cmd *cobra.Command, argv []string) error {
			slug := argv[0]
			conv, err := collectWidget(cmd, a.Now())
			if err != nil {
				return err
			}
			conv["slug"] = slug
			if conv["name"] == nil {
				conv["name"] = slug
			}
			b, err := bf.build(a, conv)
			if err != nil {
				return err
			}
			resp, err := a.call(cmd.Context(), "createWidget", nil, nil, b)
			if err != nil {
				return err
			}
			return a.out().Printf(resp.Body, "created widget %s", slug)
		},
	}
	addFields(c, widgetMetaFields)
	addFields(c, widgetContentFields)
	addFields(c, targetFields)
	addCheckFlag(c)
	bf.register(c)
	return c
}

// checkSeverities are the severities a status widget's checks take, matched
// case-sensitively by the server.
var checkSeverities = []string{"success", "info", "warning", "critical"}

func addCheckFlag(c *cobra.Command) {
	c.Flags().StringArray("check", nil, "status template: one check as label=severity (repeatable, up to 20), a label of up to 32 characters and success, info, warning or critical; on update the checks given replace the stored ones")
}

// collectWidget collects the widget flags, --check included, and holds
// --segments and --check to what the server takes.
func collectWidget(cmd *cobra.Command, now time.Time) (map[string]any, error) {
	conv, err := collectFields(cmd, slices.Concat(widgetMetaFields, widgetContentFields, targetFields), now)
	if err != nil {
		return nil, err
	}
	content, _ := conv["content"].(map[string]any)
	if n, ok := content["segments"].(int64); ok && (n < 2 || n > 10) {
		return nil, usagef("--segments: want 2 to 10, got %d", n)
	}
	vals, _ := cmd.Flags().GetStringArray("check")
	if len(vals) == 0 {
		return conv, nil
	}
	if len(vals) > 20 {
		return nil, usagef("--check: at most 20 checks, got %d", len(vals))
	}
	checks := make([]any, 0, len(vals))
	for _, v := range vals {
		// A severity holds no "=", so a label may.
		i := strings.LastIndexByte(v, '=')
		if i < 0 {
			return nil, usagef("--check %q: want label=severity", v)
		}
		label, sev := v[:i], v[i+1:]
		switch n := utf8.RuneCountInString(label); {
		case strings.TrimSpace(label) == "":
			return nil, usagef("--check %q: the label is empty", v)
		case n > 32:
			return nil, usagef("--check %q: the label has %d characters, at most 32 fit", v, n)
		case !slices.Contains(checkSeverities, sev):
			return nil, usagef("--check %q: want severity success, info, warning or critical, got %q", v, sev)
		}
		checks = append(checks, map[string]any{"label": label, "severity": sev})
	}
	if err := body.Set(conv, "content.checks", checks); err != nil {
		return nil, err
	}
	return conv, nil
}

// widgetClears are update's flags that clear a setting with null: a look, so
// the one picked in the app applies again, or segments and checks, which a
// move to another template needs gone.
var widgetClears = []struct{ flag, with, path, usage string }{
	{"no-style", "style", "content.style", "clear the style, so the one picked in the app applies again"},
	{"no-style-for", "style-for", "content.style_by_size", "clear every per-size style"},
	{"no-density", "density", "content.density", "clear the row density, so the one picked in the app applies again"},
	{"no-density-for", "density-for", "content.density_by_size", "clear every per-size row density"},
	{"no-segments", "segments", "content.segments", "clear the segments; the update that moves a widget holding them to another template needs it"},
	{"no-checks", "check", "content.checks", "clear the checks; the update that moves a widget holding them to another template needs it"},
}

func newWidgetUpdateCmd(a *App) *cobra.Command {
	var bf bodyFlags
	var noTarget bool
	c := &cobra.Command{
		Use:   "update <slug>",
		Short: "Update a widget",
		Long: `Update a widget with a JSON merge patch: content fields you leave out keep
their stored value, and null clears one. --no-style, --no-style-for,
--no-density and --no-density-for clear those settings. The pick made in the
app applies again once both the general and the per-size setting are cleared;
until then the one still stored decides. --style-for and --density-for replace the whole stored
per-size setting: repeat them for every size you want to keep.

--check replaces every stored check, so repeat it for each one you want to
keep. Moving a widget that holds segments or checks to another template takes
--no-segments or --no-checks in the same update.`,
		Args:        checkArgs,
		Annotations: map[string]string{"operation": "updateWidget"},
		RunE: func(cmd *cobra.Command, argv []string) error {
			slug := argv[0]
			conv, err := collectWidget(cmd, a.Now())
			if err != nil {
				return err
			}
			if noTarget {
				if _, set := conv["target"]; set {
					return usagef("--no-target cannot be used with --target-groups, --target-tags or --target-members")
				}
				conv["target"] = nil
			}
			for _, cl := range widgetClears {
				if on, _ := cmd.Flags().GetBool(cl.flag); !on {
					continue
				}
				if cmd.Flags().Changed(cl.with) {
					return usagef("--%s cannot be used with --%s", cl.flag, cl.with)
				}
				if err := body.Set(conv, cl.path, nil); err != nil {
					return err
				}
			}
			b, err := bf.build(a, conv)
			if err != nil {
				return err
			}
			if len(b) == 0 {
				return usagef("nothing to update: set a flag, -f/-F or --data")
			}
			// The API requires content on every update, even an empty one.
			if b["content"] == nil {
				b["content"] = map[string]any{}
			}
			resp, err := a.call(cmd.Context(), "updateWidget", map[string]string{"slug": slug}, nil, b)
			if err != nil {
				return err
			}
			return a.out().Printf(resp.Body, "updated widget %s", slug)
		},
	}
	addFields(c, widgetMetaFields)
	addFields(c, widgetContentFields)
	addFields(c, targetFields)
	addCheckFlag(c)
	c.Flags().BoolVar(&noTarget, "no-target", false, "organization keys: clear the target, so everyone the routing rules allow gets it")
	for _, cl := range widgetClears {
		c.Flags().Bool(cl.flag, false, cl.usage)
	}
	bf.register(c)
	return c
}

func newWidgetDeleteCmd(a *App) *cobra.Command {
	return &cobra.Command{
		Use:         "delete <slug>",
		Short:       "Delete a widget",
		Args:        checkArgs,
		Annotations: map[string]string{"operation": "deleteWidget"},
		RunE: func(cmd *cobra.Command, argv []string) error {
			if _, err := a.call(cmd.Context(), "deleteWidget", map[string]string{"slug": argv[0]}, nil, nil); err != nil {
				return err
			}
			a.out().Human("deleted widget %s", argv[0])
			return nil
		},
	}
}
