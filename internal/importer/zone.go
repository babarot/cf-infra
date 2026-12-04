package importer

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/babarot/cf-infra/internal/dns"
	"github.com/babarot/cf-infra/internal/manifest"
	"github.com/babarot/cf-infra/internal/resolve"
	"github.com/babarot/cf-infra/internal/zonesetting"
)

// proxiable are the types whose proxied flag a manifest writes.
var proxiable = map[string]bool{"A": true, "AAAA": true, "CNAME": true}

func (im *Importer) zone(ctx context.Context, name string) ([]File, error) {
	var found []resolve.Zone
	for _, z := range im.zones {
		if z.Name == strings.ToLower(name) {
			found = append(found, z)
		}
	}
	switch len(found) {
	case 0:
		return nil, fmt.Errorf("zone %s does not exist, or the token cannot see it", name)
	case 1:
	default:
		// The same zone name in several accounts: write each with its
		// account.
	}
	var files []File
	for _, z := range found {
		f, err := im.oneZone(ctx, z, len(found) > 1)
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	return files, nil
}

func (im *Importer) oneZone(ctx context.Context, z resolve.Zone, ambiguous bool) (File, error) {
	records, err := dns.Fetch(ctx, im.Client, z.ID)
	if err != nil {
		return File{}, fmt.Errorf("DNS records cannot be read: %w", err)
	}
	var left []string

	// Settings: only on the plan they were checked on (ADR-009).
	var settings []string
	if z.Plan != zonesetting.FreePlan {
		left = append(left, fmt.Sprintf("zone settings are not written: the zone is on the %s plan, and cf-infra checked them on the free plan only", z.Plan))
	} else {
		remote, err := zonesetting.Fetch(ctx, im.Client, z.ID)
		if err != nil {
			return File{}, fmt.Errorf("zone settings cannot be read: %w", err)
		}
		for _, id := range manifest.SettingIDs() {
			r, ok := remote[id]
			if !ok {
				continue
			}
			var v string
			if json.Unmarshal(r.Value, &v) != nil {
				left = append(left, fmt.Sprintf("zone setting %s is not written: its value %s is not a string", id, string(r.Value)))
				continue
			}
			if msg := manifest.CheckSetting(id, v); msg != "" {
				left = append(left, fmt.Sprintf("zone setting %s is not written: %s", id, msg))
				continue
			}
			settings = append(settings, "    "+id+": "+quote(v)+"\n")
		}
	}

	// Records.
	tunnels, tunnelErr := im.tunnelList(ctx, z.AccountID)
	readOnly, unsupported := 0, 0
	// A set with a value a manifest cannot hold is left out whole: leaving
	// out one value of a set written whole would delete it.
	type setKey struct{ typ, name string }
	bad := map[setKey]string{}
	for _, r := range records {
		if r.ReadOnly || !manifest.SupportedType(r.Type) {
			continue
		}
		if _, err := manifest.Content(r.Type, r.Content); err != nil {
			bad[setKey{r.Type, r.Name}] = err.Error()
		}
	}
	for k, why := range bad {
		left = append(left, fmt.Sprintf("%s %s is not written: %s", k.typ, manifest.RelativeName(z.Name, k.name), why))
	}
	sort.Strings(left)
	var lines []recordLine
	for _, r := range records {
		if _, ok := bad[setKey{r.Type, r.Name}]; ok {
			continue
		}
		switch {
		case r.ReadOnly:
			readOnly++
			continue
		case !manifest.SupportedType(r.Type):
			unsupported++
			continue
		}
		l, note := im.record(z, r, tunnels, tunnelErr)
		if note != "" {
			left = append(left, note)
		}
		lines = append(lines, l)
	}
	if readOnly > 0 {
		left = append(left, count(readOnly, "read-only record", "read-only records")+" (made by Workers or R2) "+isAre(readOnly)+" not written; cf-infra does not compare them")
	}
	if unsupported > 0 {
		left = append(left, count(unsupported, "record of a type", "records of types")+" cf-infra cannot write "+isAre(unsupported)+" not written; plan does not compare them")
	}
	sort.SliceStable(lines, func(i, j int) bool {
		a, b := lines[i], lines[j]
		if a.typ != b.typ {
			return a.typ < b.typ
		}
		if a.name != b.name {
			return a.name < b.name
		}
		return a.text < b.text
	})

	account := ""
	if ambiguous {
		account = "  account: " + quote(z.AccountName) + "\n"
	}
	var b strings.Builder
	b.WriteString(header(left, manifest.KindZone, z.Name, account))
	b.WriteString("spec:\n")
	if len(settings) > 0 {
		b.WriteString("  settings:\n")
		for _, s := range settings {
			b.WriteString(s)
		}
	}
	if len(lines) == 0 {
		b.WriteString("  records: []\n")
	} else {
		b.WriteString("  records:\n")
		for _, l := range lines {
			b.WriteString("    - " + l.text + "\n")
		}
	}
	return File{
		Path:    "zones/" + fileName(z.Name, account, z.AccountName) + ".yaml",
		Body:    []byte(b.String()),
		Summary: fmt.Sprintf("%d records, %d settings", len(lines), len(settings)),
		Left:    left,
	}, nil
}

type recordLine struct {
	typ, name, text string
}

// record writes one record as a flow mapping. A CNAME to a Tunnel of the
// zone's account is written as tunnel: <name>.
func (im *Importer) record(z resolve.Zone, r dns.Record, tunnels []resolve.Tunnel, tunnelErr error) (recordLine, string) {
	name := manifest.RelativeName(z.Name, r.Name)
	// A relative name that reads back as another name (www.example.com
	// in example.com, stored as www.example.com.example.com) is written
	// whole.
	if back, err := manifest.FQDN(z.Name, name); err != nil || back != r.Name {
		name = r.Name
	}
	fields := []string{"name: " + quote(name), "type: " + r.Type}
	note := ""
	content := "content: " + quote(r.Content)
	if id, ok := strings.CutSuffix(r.Content, ".cfargotunnel.com"); ok && r.Type == "CNAME" {
		var match []resolve.Tunnel
		for _, t := range tunnels {
			if t.ID == id {
				match = append(match, t)
			}
		}
		named := 0
		for _, t := range tunnels {
			if len(match) == 1 && t.Name == match[0].Name {
				named++
			}
		}
		switch {
		case tunnelErr != nil:
			note = fmt.Sprintf("%s %s points to a Tunnel, written as its address: Tunnels cannot be listed", r.Type, name)
		case len(match) == 1 && named == 1:
			content = "tunnel: " + quote(match[0].Name)
		default:
			note = fmt.Sprintf("%s %s points to a Tunnel this account does not have, written as its address", r.Type, name)
		}
	}
	fields = append(fields, content)
	if r.Type == "MX" {
		fields = append(fields, "priority: "+strconv.Itoa(r.Priority))
	}
	if r.TTL != 1 {
		fields = append(fields, "ttl: "+strconv.Itoa(r.TTL))
	}
	if proxiable[r.Type] {
		fields = append(fields, "proxied: "+strconv.FormatBool(r.Proxied))
	}
	if r.Comment != "" {
		fields = append(fields, "comment: "+quote(r.Comment))
	}
	return recordLine{typ: r.Type, name: name, text: "{ " + strings.Join(fields, ", ") + " }"}, note
}

// fileName is a file's base name: the zone or object name, with the
// account when it is written.
func fileName(name, accountLine, account string) string {
	if accountLine == "" {
		return safe(name)
	}
	return safe(account) + "/" + safe(name)
}

// safe keeps a name usable as a file name.
func safe(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == 0 || r == ':' {
			return '_'
		}
		return r
	}, s)
}

// count writes n with the singular or the plural form.
func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

func isAre(n int) string {
	if n == 1 {
		return "is"
	}
	return "are"
}
