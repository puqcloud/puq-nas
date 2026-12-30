// SPDX-License-Identifier: GPL-3.0-or-later

package providers

import (
	"testing"

	"github.com/puqcloud/puq-nas/internal/remotestorage"
)

func FuzzValidateNFSSpec(f *testing.F) {
	f.Add("192.168.131.77", "/export/NFS-4000", "4.2")
	f.Add("nas.local", "/srv/share", "auto")
	f.Add("", "/export/bad", "3")
	f.Add("127.0.0.1", "../escape", "4.1")
	f.Add("host;rm -rf /", "/export/test", "99")

	f.Fuzz(func(t *testing.T, server, exportPath, version string) {
		cfg := remotestorage.Config{
			ID:         "rs-fuzz",
			Name:       "fuzz-nfs",
			Type:       remotestorage.TypeNFS,
			Server:     server,
			Export:     exportPath,
			NFSVersion: version,
		}
		_, _, _ = validateNFSSpec(cfg)
	})
}
