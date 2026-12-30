package storagecompact

import "testing"

func TestValidateGatesApply(t *testing.T) {
	o := Options{Apply: true, ExpectedDatabase: "agentflow", AllowEnv: "true", BackupID: "b"}
	for n, m := range map[string]func(*Options){"backup": func(x *Options) { x.BackupID = "" }, "env": func(x *Options) { x.AllowEnv = "" }, "identity": func(x *Options) { x.ExpectedDatabase = "other" }} {
		x := o
		m(&x)
		if err := Validate(x, "agentflow", 10, 1); err == nil {
			t.Errorf("%s accepted", n)
		}
	}
	if err := Validate(Options{}, "", 0, 999); err != nil {
		t.Fatal(err)
	}
}
func TestValidateDisk(t *testing.T) {
	o := Options{Apply: true, BackupID: "b", ExpectedDatabase: "db", AllowEnv: "true", MinFreeBytes: 5}
	if err := Validate(o, "db", 10, 6); err == nil {
		t.Fatal("disk shortage accepted")
	}
}

func TestValidateRejectsOverflow(t *testing.T) {
	o := Options{Apply: true, BackupID: "b", ExpectedDatabase: "db", AllowEnv: "true", MinFreeBytes: 5}
	if err := Validate(o, "db", 100, ^uint64(0)-1); err == nil {
		t.Fatal("overflow accepted")
	}
}
