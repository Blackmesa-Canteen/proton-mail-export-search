package i18n

import (
	"reflect"
	"regexp"
	"slices"
	"testing"
)

var verb = regexp.MustCompile(`%[-+# 0-9.]*[a-zA-Z%]`)

// Both tables must fill every field, and a format must take the same
// arguments in both languages or one of them would print "%!d(MISSING)".
func TestTablesAreComplete(t *testing.T) {
	ev, zv := reflect.ValueOf(en), reflect.ValueOf(zh)
	for i := range ev.NumField() {
		name := ev.Type().Field(i).Name
		switch ev.Field(i).Kind() {
		case reflect.String:
			e, z := ev.Field(i).String(), zv.Field(i).String()
			if e == "" || z == "" {
				t.Errorf("%s: empty translation (en %q, zh %q)", name, e, z)
			}
			if name == "Usage" || name == "Help" || name == "DeepPercent" {
				continue // prose with literal % signs or reordered text
			}
			if ef, zf := verb.FindAllString(e, -1), verb.FindAllString(z, -1); !slices.Equal(ef, zf) {
				t.Errorf("%s: format verbs differ: en %q, zh %q", name, ef, zf)
			}
		case reflect.Map:
			em, zm := ev.Field(i).Interface().(map[string]string), zv.Field(i).Interface().(map[string]string)
			if len(em) == 0 || len(em) != len(zm) {
				t.Errorf("%s: en has %d entries, zh has %d", name, len(em), len(zm))
			}
			for k, v := range em {
				if v == "" || zm[k] == "" {
					t.Errorf("%s[%q]: empty translation", name, k)
				}
			}
		}
	}
}

func TestDetect(t *testing.T) {
	cases := []struct {
		pmf, lcAll, lcMessages, lang string
		want                         Lang
	}{
		{"", "", "", "", EN},
		{"zh", "", "", "en_US.UTF-8", ZH},
		{"en", "zh_TW.UTF-8", "", "", EN},
		{"ZH", "", "", "", ZH},
		{"", "", "", "zh_TW.UTF-8", ZH},
		{"", "", "zh_HK", "en_US.UTF-8", ZH},
		{"", "en_US.UTF-8", "zh_TW", "zh_TW", EN},
		{"", "", "", "C", EN},
		{"fr", "", "", "zh_CN", ZH}, // unsupported PMF_LANG falls through to the locale
	}
	for _, c := range cases {
		t.Setenv("PMF_LANG", c.pmf)
		t.Setenv("LC_ALL", c.lcAll)
		t.Setenv("LC_MESSAGES", c.lcMessages)
		t.Setenv("LANG", c.lang)
		if got := Detect(); got != c.want {
			t.Errorf("Detect(%+v) = %q, want %q", c, got, c.want)
		}
	}
	if For(ZH).Lang != ZH || For(EN).Lang != EN || For("xx").Lang != EN {
		t.Error("For returns the wrong table")
	}
}
