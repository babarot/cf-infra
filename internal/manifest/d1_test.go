package manifest

import (
	"strings"
	"testing"
)

func TestD1Validate(t *testing.T) {
	db := func(meta, spec string) string {
		return "apiVersion: cf-infra/v1alpha1\nkind: D1Database\nmetadata: { name: app" + meta + " }\nspec:\n" + spec
	}
	for _, tc := range []struct{ body, want string }{
		{"apiVersion: cf-infra/v1alpha1\nkind: D1Database\nmetadata: {}\nspec: {}\n", "metadata.name is missing"},
		{db(", jurisdiction: fedramp", "  {}\n"), "jurisdiction fedramp is not supported"},
		{db(", jurisdiction: default", "  {}\n"), `jurisdiction is "default"`},
		{db("", "  primary_location_hint: WEUR\n"), `primary_location_hint is "WEUR"`},
		{db(", jurisdiction: eu", "  primary_location_hint: weur\n"), "primary_location_hint is written for a database in jurisdiction eu"},
		{db("", "  read_replication: {}\n"), "read_replication has no mode"},
		{db("", "  read_replication: { mode: on }\n"), `read_replication.mode is "on"`},
		{db("", "  {}\n---\n") + db(", jurisdiction: eu", "  {}\n"), "is also written at"},
	} {
		set, err := Load([]string{write(t, tc.body)})
		if err != nil {
			t.Fatalf("%s: %v", tc.body, err)
		}
		if errs, _ := Validate(set); len(errs) == 0 || !strings.Contains(errs.Error(), tc.want) {
			t.Errorf("%swant %q, got %v", tc.body, tc.want, errs)
		}
	}
	ok := db(", jurisdiction: eu", "  read_replication: { mode: auto }\n---\n") + db(", account: other", "  primary_location_hint: weur\n  read_replication: { mode: disabled }\n")
	set, err := Load([]string{write(t, ok)})
	if err != nil {
		t.Fatal(err)
	}
	if errs, _ := Validate(set); len(errs) > 0 {
		t.Errorf("want no errors, got %v", errs)
	}
	if len(set.Databases) != 2 || set.Databases[0].Spec.ReadReplication.Mode != "auto" {
		t.Errorf("databases: %+v", set.Databases)
	}
	if _, err := Load([]string{write(t, db("", "  location_hint: weur\n"))}); err == nil {
		t.Errorf("an unknown key loads")
	}
}
