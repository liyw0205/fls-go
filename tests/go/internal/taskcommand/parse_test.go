package taskcommand

import (
	"slices"
	"testing"
	"time"
)

func TestTaskArguments(t *testing.T) {
	line := `task -l -m 1.5m "./dir/x y.py" conc KEY max-2 2 1 -- now -- "a b" ''`
	task, err := Parse(line)
	if err != nil || task.Path != "./dir/x y.py" || task.Mode != "conc" || task.Key != "KEY" || !task.ShowLog || task.Timeout == nil || *task.Timeout != 90*time.Second || !slices.Equal(task.Args, []string{"now", "--", "a b", ""}) {
		t.Fatalf("task=%+v err=%v", task, err)
	}
	numbers, err := task.Accounts(3)
	if err != nil || !slices.Equal(numbers, []int{3, 2, 1}) {
		t.Fatal(numbers, err)
	}
	paths := InspectTaskPaths(line)
	if paths.Opaque || !slices.Equal(paths.Paths, []string{"./dir/x y.py"}) {
		t.Fatal(paths)
	}
	if err := CheckPlatform("task -m 1 bad.ps1 now"); err == nil {
		t.Fatal("flag bypassed platform policy")
	}
}

func TestTaskSelectorsAndLiteralArguments(t *testing.T) {
	for _, item := range []struct {
		raw  string
		want []int
	}{
		{"", []int{1, 2, 3, 4}}, {"4_3 2~1 1-max", []int{4, 3, 2, 1}}, {`"1 3" max`, []int{1, 3, 4}},
	} {
		task, err := Parse("task x.py desi ACCOUNT " + item.raw)
		if err != nil {
			t.Fatal(err)
		}
		got, err := task.Accounts(4)
		if err != nil || !slices.Equal(got, item.want) {
			t.Fatal(item.raw, got, err)
		}
	}
	for _, bad := range []string{"0", "1-max 5", "1-9999999999999999999999999", "1;echo", "0-2"} {
		task, err := Parse("task x.py conc KEY " + bad)
		if err == nil {
			_, err = task.Accounts(4)
		}
		if err != ErrAccounts {
			t.Fatal("unusable selector accepted", bad, err)
		}
	}
	for _, line := range []string{`task x.py -m 1 -l now -- --flag`, `task x.py -- -m 1 -l now --flag`} {
		task, err := Parse(line)
		if err != nil || task.ShowLog || task.Timeout != nil || task.Mode != "" || !slices.Equal(task.Args, []string{"-m", "1", "-l", "now", "--flag"}) {
			t.Fatal(line, task, err)
		}
	}
}
