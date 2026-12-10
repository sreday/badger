package snort

import "testing"

// Every person here is invented.

func TestCertNameUsable(t *testing.T) {
	good := []string{"Priya", "Priya R", "John S", "Arun K.", "Michael Fox", "José Álvarez", "Rose Wolf-Berg", "Li Na", "Thu Ng",
		"Katarzyna Zielińska", "Siobhán O'Brien", "Md Rahman", "Иван Петров", "李明", "Søren Ødegård"}
	bad := []string{"", "C", "K", "J", "J. K.", "Doggy", "John69", "Test", "asdf", "qwrt", "zzzz", "Mr Fox", "a@b.example", "xX_Anna_Xx", "N/A",
		"https://example.com", "Priya (SRE)", "DevOps Engineer", "One Two Three Four Five Six Seven"}
	for _, n := range good {
		if !certNameUsable(n) {
			t.Errorf("%q should be usable", n)
		}
	}
	for _, n := range bad {
		if certNameUsable(n) {
			t.Errorf("%q should not be usable", n)
		}
	}
}

func TestCertNameFromEmail(t *testing.T) {
	cases := []struct {
		typed, email, want string
		completed          bool
	}{
		{"Priya", "priya.raman@harborline.example", "Priya Raman", true},
		{"priya", "Priya.Raman@harborline.example", "Priya Raman", true},
		{"P", "priya.raman@harborline.example", "Priya Raman", true},
		{"Raman", "priya.raman@harborline.example", "Priya Raman", true},
		{"Priya R", "priya_raman@harborline.example", "Priya Raman", true},
		{"P Raman", "priya-raman@harborline.example", "Priya Raman", true},
		{"K", "katarzyna.zielinska+conf@wisla.example", "Katarzyna Zielinska", true},
		{"Jide", "j.okafor@northwind.example", "Jide Okafor", true},
		{"Ana", "ana.maria.costa@lighthouse.example", "Ana Maria Costa", true},
		// already a full name: left as typed, whatever the address says
		{"Priya Raman", "priya.raman@harborline.example", "Priya Raman", false},
		{"Priya Raman", "p.r.iyer@harborline.example", "Priya Raman", false},
		{"PRIYA RAMAN", "someone@harborline.example", "Priya Raman", false},
		{"Siobhán McDonald", "s@harborline.example", "Siobhán McDonald", false},
		// the address is not built like a name, or does not agree
		{"Priya", "info@harborline.example", "Priya", false},
		{"Priya", "sre.team@harborline.example", "Priya", false},
		{"Priya", "praman@harborline.example", "Priya", false},
		{"Priya", "priya.raman2@harborline.example", "Priya", false},
		{"Priya", "anna.berg@harborline.example", "Priya", false},
		{"Doggy", "anna.berg@harborline.example", "Doggy", false},
		{"C", "anna.berg@harborline.example", "C", false},
		{"Priya", "priya.r@harborline.example", "Priya", false},
		{"Priya R", "priya.kumar@harborline.example", "Priya R", false},
	}
	for _, c := range cases {
		got, completed := certNameFromEmail(c.typed, c.email)
		if got != c.want || completed != c.completed {
			t.Errorf("%q + %q = %q (completed %v), want %q (%v)", c.typed, c.email, got, completed, c.want, c.completed)
		}
	}
}

func TestCertName(t *testing.T) {
	for _, c := range []struct {
		typed, email string
		usable       bool
	}{
		{"J", "j…@gmail.example", false},
		{"John S", "j…@gmail.example", true},
		{"J", "john.smith@harborline.example", true},
		{"Doggy", "anna.berg@harborline.example", false},
		{"John69", "john.smith@harborline.example", false},
	} {
		if _, _, usable := certName(c.typed, c.email); usable != c.usable {
			t.Errorf("%q + %q: usable %v, want %v", c.typed, c.email, usable, c.usable)
		}
	}
}
