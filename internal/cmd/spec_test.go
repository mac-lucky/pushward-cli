package cmd

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/mac-lucky/pushward-cli/internal/api"
)

// TestSpecParity holds the operation table and the command tree to the
// OpenAPI spec: every operation the server publishes needs a command, and
// the table must not drift from the spec's methods and paths. Refresh the
// committed openapi.yaml when the API grows, then add what this reports. It
// is the public spec the API serves, the one integration keys can call, not
// the server's full one with the app's own operations.
//
// PUSHWARD_SPEC_URL=https://api.pushward.app/openapi.yaml runs it against
// the live spec instead.
func TestSpecParity(t *testing.T) {
	data := loadSpec(t)
	var spec struct {
		Paths map[string]map[string]struct {
			OperationID string `yaml:"operationId"`
			Security    []any  `yaml:"security"`
		} `yaml:"paths"`
	}
	if err := yaml.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	var fromSpec []string
	for path, methods := range spec.Paths {
		for method, op := range methods {
			if op.OperationID == "" {
				continue
			}
			fromSpec = append(fromSpec, fmt.Sprintf("%s %s %s public=%v", op.OperationID, strings.ToUpper(method), path, op.Security == nil))
		}
	}
	var fromTable []string
	for _, op := range api.Operations {
		fromTable = append(fromTable, fmt.Sprintf("%s %s %s public=%v", op.ID, op.Method, op.Path, op.Public))
	}
	slices.Sort(fromSpec)
	slices.Sort(fromTable)
	for _, s := range fromSpec {
		if !slices.Contains(fromTable, s) {
			t.Errorf("spec operation missing from api.Operations: %s", s)
		}
	}
	for _, s := range fromTable {
		if !slices.Contains(fromSpec, s) {
			t.Errorf("api.Operations entry not in the spec: %s", s)
		}
	}

	// A command that picks between operations lists them comma-separated.
	covered := map[string]string{}
	walk(NewRoot(NewApp("test", "", "")), func(c *cobra.Command) {
		if ids := c.Annotations["operation"]; ids != "" {
			for id := range strings.SplitSeq(ids, ",") {
				covered[id] = c.CommandPath()
			}
		}
	})
	known := map[string]bool{}
	for _, op := range api.Operations {
		known[op.ID] = true
		if covered[op.ID] == "" {
			t.Errorf("no command runs %s; add one and annotate it with operation=%s", op.ID, op.ID)
		}
	}
	for id, path := range covered {
		if !known[id] {
			t.Errorf("%s is annotated with unknown operation %s", path, id)
		}
	}
}

// TestWidgetFieldsInSpec holds the widget content flags to the properties the
// spec's WidgetContent has, so a flag cannot send a key the API does not take,
// and --check's severities to WidgetCheck's, so it refuses none the API takes.
func TestWidgetFieldsInSpec(t *testing.T) {
	var spec struct {
		Components struct {
			Schemas struct {
				WidgetContent struct {
					Properties map[string]any `yaml:"properties"`
				} `yaml:"WidgetContent"`
				WidgetCheck struct {
					Properties struct {
						Severity struct {
							Enum []string `yaml:"enum"`
						} `yaml:"severity"`
					} `yaml:"properties"`
				} `yaml:"WidgetCheck"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(loadSpec(t), &spec); err != nil {
		t.Fatal(err)
	}
	props := spec.Components.Schemas.WidgetContent.Properties
	for _, f := range widgetContentFields {
		if key := strings.TrimPrefix(f.path, "content."); props[key] == nil {
			t.Errorf("--%s sets content.%s, which WidgetContent does not have", f.flag, key)
		}
	}
	if props["checks"] == nil {
		t.Error("--check sets content.checks, which WidgetContent does not have")
	}
	enum := slices.Sorted(slices.Values(spec.Components.Schemas.WidgetCheck.Properties.Severity.Enum))
	if want := slices.Sorted(slices.Values(checkSeverities)); !slices.Equal(enum, want) {
		t.Errorf("--check takes severities %v, WidgetCheck has %v", want, enum)
	}
}

// TestNotificationFieldsInSpec does the same for the notification flags that
// notify and schedule create share, for the keys --action and
// --action-description set on NotificationAction, which takes no others, and
// for the length --action-description allows.
func TestNotificationFieldsInSpec(t *testing.T) {
	var spec struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]any `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(loadSpec(t), &spec); err != nil {
		t.Fatal(err)
	}
	for _, schema := range []string{"CreateNotificationRequest", "CreateScheduledNotificationRequest"} {
		props := spec.Components.Schemas[schema].Properties
		for _, f := range notificationFields {
			if key, _, _ := strings.Cut(f.path, "."); props[key] == nil {
				t.Errorf("--%s sets %s, which %s does not have", f.flag, key, schema)
			}
		}
	}
	actions, err := buttons("action", []string{"go=Go"})
	if err != nil {
		t.Fatal(err)
	}
	if err := describeActions(actions, []string{"go=Deploy now"}); err != nil {
		t.Fatal(err)
	}
	props := spec.Components.Schemas["NotificationAction"].Properties
	for key := range actions[0].(map[string]any) {
		if props[key] == nil {
			t.Errorf("--action sets %s, which NotificationAction does not have", key)
		}
	}
	if d, _ := props["description"].(map[string]any); d["maxLength"] != maxActionDescription {
		t.Errorf("--action-description takes %d characters, NotificationAction.description %v", maxActionDescription, d["maxLength"])
	}
}

func walk(c *cobra.Command, fn func(*cobra.Command)) {
	fn(c)
	for _, sub := range c.Commands() {
		walk(sub, fn)
	}
}

func loadSpec(t *testing.T) []byte {
	t.Helper()
	if u := os.Getenv("PUSHWARD_SPEC_URL"); u != "" {
		resp, err := http.Get(u) // #nosec G107 -- the developer chooses the spec URL
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("fetching %s: %d %v", u, resp.StatusCode, err)
		}
		return data
	}
	data, err := os.ReadFile("../../openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return data
}
