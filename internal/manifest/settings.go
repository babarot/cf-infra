package manifest

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Zone settings cf-infra can write (ADR-009). Each lists the values the
// API accepted on a Free zone: every value below was written to a Free
// zone and read back.
// cf-infra supports Free zones only, so a value no Free zone can write is
// an error at validation.
var settingValues = map[string][]string{
	"always_online":            onOff,
	"always_use_https":         onOff,
	"automatic_https_rewrites": onOff,
	"browser_check":            onOff,
	"email_obfuscation":        onOff,
	"http3":                    onOff,
	"ipv6":                     onOff,
	"min_tls_version":          {"1.0", "1.1", "1.2", "1.3"},
	"opportunistic_encryption": onOff,
	"security_level":           {"essentially_off", "low", "medium", "high", "under_attack"},
	"ssl":                      {"off", "flexible", "full", "strict"},
}

// leftOut are settings kept off the list on purpose, with why.
var leftOut = map[string]string{
	// Setting tls_1_3 to zrt turns 0rtt on and leaving zrt turns it
	// off, and setting 0rtt changes tls_1_3. A plan that showed one would
	// apply a change to the other that it did not show (ADR-001).
	"tls_1_3": "writing it also changes 0rtt, a change the plan would not show",
	"0rtt":    "writing it also changes tls_1_3, a change the plan would not show",
}

var onOff = []string{"on", "off"}

// notOnFree are values the API takes on other plans but refused on a Free
// zone, with what it said.
var notOnFree = map[string]map[string]string{
	"security_level": {"off": "only Enterprise zones can turn the security level off"},
	"ssl":            {"origin_pull": "only Enterprise zones can use origin_pull"},
}

// SettingIDs returns the settings cf-infra can write, sorted.
func SettingIDs() []string {
	ids := make([]string, 0, len(settingValues))
	for id := range settingValues {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// CheckSetting reports why a manifest cannot write value to setting id, or
// "" when it can.
func CheckSetting(id, value string) string {
	values, ok := settingValues[id]
	if why, left := leftOut[id]; left {
		return fmt.Sprintf("zone setting %s is not managed by cf-infra: %s", id, why)
	}
	if !ok {
		return fmt.Sprintf("zone setting %s is not one cf-infra manages; it manages %s", id, strings.Join(SettingIDs(), ", "))
	}
	if slices.Contains(values, value) {
		return ""
	}
	if why, ok := notOnFree[id][value]; ok {
		return fmt.Sprintf("%s: %s, and cf-infra supports Free zones only", id, why)
	}
	return fmt.Sprintf("%s is %q, want one of %s", id, value, strings.Join(values, ", "))
}
