// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestListActiveMDArraysExceptMD0(t *testing.T) {
	tmp := filepath.Join(t.TempDir(), "mdstat")
	content := `Personalities : [raid1] [raid6]
md13 : active raid6 sda6[0] sdc6[1]
md10 : active raid6 sda3[0] sdc3[1]
md1 : active raid1 sda2[0] sdb2[1]
md0 : active raid1 sda1[0] sdb1[1]
unused devices: <none>
`
	if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	got := listActiveMDArraysExceptMD0(tmp)
	want := []string{"md13", "md10", "md1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("listActiveMDArraysExceptMD0 = %v, want %v", got, want)
	}
}
