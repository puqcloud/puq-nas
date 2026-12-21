// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/puqcloud/puq-nas/internal/runtime"
)

func TestFileServicesConfigValidationAndGenerators(t *testing.T) {
	volMount := t.TempDir()
	m, rt, _, aclCalls := newTestSharedFolderManager(t, volMount)

	sfRW, err := m.CreateSharedFolder(CreateSharedFolderRequest{Name: "media", VolumeID: "vol-1"})
	if err != nil {
		t.Fatal(err)
	}
	sfRO, err := m.CreateSharedFolder(CreateSharedFolderRequest{Name: "backups", VolumeID: "vol-1"})
	if err != nil {
		t.Fatal(err)
	}

	rules := []NFSRule{
		{Host: "192.168.131.0/24", Privilege: "rw", Squash: "root_to_guest", Security: "sys", Async: true, NonPrivilegedPort: true, CrossMount: true},
		{Host: "10.0.0.5", Privilege: "ro", Squash: "all_to_admin", Security: "sys"},
	}
	if _, err := m.UpdateSharedFolder(sfRW.ID, UpdateSharedFolderRequest{NFSRules: &rules}); err != nil {
		t.Fatalf("UpdateSharedFolder NFS rules: %v", err)
	}

	aliceUser, err := rt.CreateUser(runtime.CreateUserRequest{
		Username:    "alice",
		Password:    "StrongPass99!",
		FolderPerms: map[string]string{sfRW.ID: runtime.FolderPermReadWrite, sfRO.ID: runtime.FolderPermReadOnly},
		AppPerms:    map[string]string{runtime.AppSMB: runtime.AppPermAllow, runtime.AppSFTP: runtime.AppPermAllow, runtime.AppFTP: runtime.AppPermAllow},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = rt.CreateUser(runtime.CreateUserRequest{
		Username:    "bob",
		Password:    "StrongPass99!",
		FolderPerms: map[string]string{sfRW.ID: runtime.FolderPermNoAccess, sfRO.ID: runtime.FolderPermReadWrite},
		AppPerms:    map[string]string{runtime.AppSMB: runtime.AppPermDeny, runtime.AppSFTP: runtime.AppPermDeny},
	})
	if err != nil {
		t.Fatal(err)
	}
	deact := true
	if _, err := rt.CreateUser(runtime.CreateUserRequest{
		Username:    "charlie",
		Password:    "StrongPass99!",
		FolderPerms: map[string]string{sfRW.ID: runtime.FolderPermReadWrite},
		AppPerms:    map[string]string{runtime.AppSMB: runtime.AppPermAllow},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.UpdateUser("charlie", runtime.UpdateUserRequest{Deactivated: &deact}); err != nil {
		t.Fatal(err)
	}

	// Reject FTP/SFTP port collision.
	bad := DefaultFileServicesConfig()
	bad.FTP.Enabled = true
	bad.SFTP.Enabled = true
	bad.FTP.Port = 2222
	bad.SFTP.Port = 2222
	if _, err := m.UpdateFileServicesConfig(bad); err == nil {
		t.Fatal("expected FTP/SFTP port collision error")
	}

	// Verify SyncAllSharedFolderACLs generated strict numeric-UID user ACLs.
	if err := m.SyncAllSharedFolderACLs(); err != nil {
		t.Fatalf("SyncAllSharedFolderACLs: %v", err)
	}
	if len(*aclCalls) < 2 {
		t.Fatalf("expected ACL hook calls for 2 shares, got %d", len(*aclCalls))
	}
	aliceUID := strconv.Itoa(aliceUser.UID)
	var sawAliceRW, sawAliceDefaultRW bool
	for _, call := range *aclCalls {
		joined := strings.Join(call, " ")
		if strings.Contains(joined, "u:"+aliceUID+":rwX") {
			sawAliceRW = true
		}
		if strings.Contains(joined, "d:u:"+aliceUID+":rwX") {
			sawAliceDefaultRW = true
		}
	}
	if !sawAliceRW || !sawAliceDefaultRW {
		t.Fatalf("expected numeric UID ACLs u:%s:rwX and d:u:%s:rwX in %+v", aliceUID, aliceUID, *aclCalls)
	}

	users, groups, err := rt.IdentitySnapshot()
	if err != nil {
		t.Fatal(err)
	}
	folders, err := m.ListSharedFolders()
	if err != nil {
		t.Fatal(err)
	}

	// SMB passwd skips deactivated charlie and keeps NT hashes for active users.
	smbPwd := buildSMBPasswdContent(users)
	if !strings.Contains(smbPwd, "alice:") || strings.Contains(smbPwd, "charlie:") {
		t.Fatalf("unexpected smbpasswd content:\n%s", smbPwd)
	}

	// smb.conf permissions enforcement.
	cfg := DefaultFileServicesConfig()
	cfg.SMB.Enabled = true
	smbConf := buildSMBConf(cfg.SMB, "puqnas-test", folders, users, groups, true, volMount+"/@homes")
	if !strings.Contains(smbConf, "usershare max shares = 0") {
		t.Fatalf("expected usershare max shares = 0 in smb.conf:\n%s", smbConf)
	}
	if !strings.Contains(smbConf, "inherit acls = yes") {
		t.Fatalf("expected inherit acls = yes in smb.conf:\n%s", smbConf)
	}
	for _, directive := range []string{
		"restrict anonymous = 2",
		"socket options = TCP_NODELAY",
		"aio read size = 1",
		"aio write size = 1",
		"use sendfile = yes",
		"min receivefile size = 16384",
		"server multi channel support = yes",
		"deadtime = 15",
		"max open files = 65536",
	} {
		if !strings.Contains(smbConf, directive) {
			t.Fatalf("expected %q in smb.conf:\n%s", directive, smbConf)
		}
	}
	if got := nfsdThreadCount(1); got != 16 {
		t.Fatalf("expected nfsdThreadCount(1)=16, got %d", got)
	}
	if got := nfsdThreadCount(4); got != 16 {
		t.Fatalf("expected nfsdThreadCount(4)=16, got %d", got)
	}
	if got := nfsdThreadCount(8); got != 32 {
		t.Fatalf("expected nfsdThreadCount(8)=32, got %d", got)
	}
	if got := nfsdThreadCount(32); got != 64 {
		t.Fatalf("expected nfsdThreadCount(32)=64, got %d", got)
	}
	if !strings.Contains(smbConf, "write list = alice") && !strings.Contains(smbConf, ", alice") {
		t.Fatalf("expected alice in write list:\n%s", smbConf)
	}
	if !strings.Contains(smbConf, "invalid users = ") || !strings.Contains(smbConf, "bob") || !strings.Contains(smbConf, "charlie") {
		t.Fatalf("expected denied/deactivated users in invalid users:\n%s", smbConf)
	}
	if !strings.Contains(smbConf, "vfs objects = btrfs\n") {
		t.Fatalf("expected vfs_btrfs enabled by default in smb.conf:\n%s", smbConf)
	}
	if strings.Contains(smbConf, "catia fruit streams_xattr") {
		t.Fatalf("expected vfs_fruit disabled by default:\n%s", smbConf)
	}
	fruitCfg := cfg.SMB
	fruitCfg.EnableMacOSFruit = true
	fruitConf := buildSMBConfWithInterfaces(fruitCfg, "puq-nas", folders, users, groups, false, "", []string{"br0", "br-vm", "bond0.20"})
	if !strings.Contains(fruitConf, "vfs objects = btrfs catia fruit streams_xattr") || !strings.Contains(fruitConf, "fruit:nfs_aces = no") {
		t.Fatalf("expected vfs_btrfs + vfs_fruit directives when EnableMacOSFruit=true:\n%s", fruitConf)
	}
	noCloneCfg := cfg.SMB
	noCloneCfg.DisableBtrfsFastClone = true
	noCloneConf := buildSMBConf(noCloneCfg, "puq-nas", folders, users, groups, false, "")
	if strings.Contains(noCloneConf, "vfs objects = btrfs") {
		t.Fatalf("expected vfs_btrfs omitted when DisableBtrfsFastClone=true:\n%s", noCloneConf)
	}
	if !strings.Contains(fruitConf, "interfaces = lo br0 br-vm bond0.20") || !strings.Contains(fruitConf, "bind interfaces only = no") {
		t.Fatalf("expected multi-subnet bridge/bond/VLAN interfaces without Docker bridges in smb.conf:\n%s", fruitConf)
	}

	// NFS exports verify short /export/<name> path + fsid + all squash modes & flags.
	exports := buildNFSExports(cfg.NFS, folders)
	if !strings.Contains(exports, "/export/media ") {
		t.Fatalf("expected short /export/media path:\n%s", exports)
	}
	if !strings.Contains(exports, "192.168.131.0/24(rw,async,no_subtree_check,fsid=") ||
		!strings.Contains(exports, "insecure,crossmnt,root_squash,anonuid=65534,anongid=65534,sec=sys)") {
		t.Fatalf("unexpected NFS export line for root_to_guest:\n%s", exports)
	}
	if !strings.Contains(exports, "10.0.0.5(ro,sync,no_subtree_check,fsid=") ||
		!strings.Contains(exports, "secure,all_squash,anonuid=1000,anongid=1000,sec=sys)") {
		t.Fatalf("unexpected NFS export line for all_to_admin:\n%s", exports)
	}

	// SFTP sshd_config chroot & AllowUsers (default port 2222).
	if cfg.SFTP.Port != 2222 {
		t.Fatalf("expected default SFTP port 2222, got %d", cfg.SFTP.Port)
	}
	cfg.SFTP.Enabled = true
	sshdConf := buildSFTPSSHDConfig(cfg.SFTP, sftpHostKeyRun, []string{"alice"})
	if !strings.Contains(sshdConf, "Port 2222") {
		t.Fatalf("expected Port 2222 in sshd_config:\n%s", sshdConf)
	}
	if !strings.Contains(sshdConf, "AllowUsers alice") || !strings.Contains(sshdConf, "ChrootDirectory /run/puqnas/sftp-root/%u") {
		t.Fatalf("unexpected sshd_config:\n%s", sshdConf)
	}
	emptyConf := buildSFTPSSHDConfig(cfg.SFTP, sftpHostKeyRun, nil)
	if !strings.Contains(emptyConf, "DenyUsers *") {
		t.Fatalf("expected DenyUsers * when allowedUsers empty:\n%s", emptyConf)
	}
}

func TestNFSOverlayRootDetectionAndManagedProcRespawn(t *testing.T) {
	legacyMounts := "/dev/md0 /mnt/md0 ext4 ro,relatime 0 0\noverlay / overlay rw,relatime,lowerdir=/mnt/squash,upperdir=/mnt/overlay/upper,workdir=/mnt/overlay/work,uuid=on 0 0\n"
	if rootSupportsNFSv4PseudoRoot(legacyMounts) {
		t.Fatal("expected OverlayFS without nfs_export=on to report rootSupportsNFSv4PseudoRoot=false")
	}
	if got := resolveEffectiveNFSMaxProtocol("NFSv4.1", false); got != "NFSv3" {
		t.Fatalf("expected automatic NFSv3 fallback when OverlayFS lacks nfs_export=on, got %q", got)
	}

	exportReadyMounts := "/dev/md0 /mnt/md0 ext4 ro,relatime 0 0\noverlay / overlay rw,relatime,lowerdir=/mnt/squash,upperdir=/mnt/overlay/upper,workdir=/mnt/overlay/work,index=on,uuid=on,nfs_export=on 0 0\n"
	if !rootSupportsNFSv4PseudoRoot(exportReadyMounts) {
		t.Fatal("expected OverlayFS with nfs_export=on to report rootSupportsNFSv4PseudoRoot=true")
	}
	if got := resolveEffectiveNFSMaxProtocol("NFSv4.1", true); got != "NFSv4.1" {
		t.Fatalf("expected NFSv4.1 when OverlayFS supports nfs_export=on, got %q", got)
	}

	// Verify managedProc automatically respawns an unexpectedly terminated daemon until stop() is called.
	var mp managedProc
	if err := mp.startOrReload("sh", []string{"-c", "sleep 30"}, ""); err != nil {
		t.Fatalf("startOrReload failed: %v", err)
	}
	defer mp.stop()
	if !mp.running() {
		t.Fatal("expected managedProc running immediately after start")
	}
	mp.mu.Lock()
	firstPID := mp.cmd.Process.Pid
	mp.mu.Unlock()
	_ = syscall.Kill(-firstPID, syscall.SIGKILL)

	deadline := time.Now().Add(4 * time.Second)
	respawned := false
	for time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		if mp.running() {
			mp.mu.Lock()
			curPID := mp.cmd.Process.Pid
			mp.mu.Unlock()
			if curPID != firstPID {
				respawned = true
				break
			}
		}
	}
	if !respawned {
		t.Fatal("expected managedProc to automatically respawn killed daemon")
	}
	mp.stop()
	if mp.running() {
		t.Fatal("expected managedProc stopped after stop()")
	}
}

func TestRenderRsyncdConf(t *testing.T) {
	cfg := RsyncConfig{Enabled: true, Port: 873, MaxConnections: 12, UseChroot: true}
	folders := []SharedFolderView{
		{
			SharedFolderRecord: SharedFolderRecord{ID: "sf-1", Name: "backups", Description: "Backup share", SubvolumePath: "/mnt/volumes/v1/backups"},
			Status:             "healthy",
		},
	}
	users := []runtime.IdentityUser{
		{
			Username:    "alice",
			AppPerms:    map[string]string{runtime.AppRsync: runtime.AppPermAllow},
			FolderPerms: map[string]string{"sf-1": runtime.FolderPermReadWrite},
		},
	}
	conf := renderRsyncdConf(cfg, folders, users, nil)
	for _, want := range []string{"port = 873", "use chroot = yes", "[backups]", "auth users = alice", "read only = no"} {
		if !strings.Contains(conf, want) {
			t.Fatalf("rsyncd.conf missing %q:\n%s", want, conf)
		}
	}
}
