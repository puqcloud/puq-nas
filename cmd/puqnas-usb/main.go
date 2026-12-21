// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/puqcloud/puq-nas/internal/version"
)

const (
	gptHeaderOffset = 512
	gptSignature    = "EFI PART"
	fatLabelMarker  = "PUQBOOT"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	switch os.Args[1] {
	case "version":
		info := version.Current()
		fmt.Printf("puqnas-usb boot=%s os=%s commit=%s\n",
			info.BootVersion, info.OSVersion, info.Commit)
	case "verify":
		if err := runVerify(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "verify failed: %v\n", err)
			os.Exit(1)
		}
	case "flash":
		if err := runFlash(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "flash failed: %v\n", err)
			os.Exit(1)
		}
	case "-h", "--help", "help":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n", os.Args[1])
		printUsage()
		os.Exit(1)
	}
}

func runVerify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	imagePath := fs.String("image", "", "Path to Boot USB image or block device")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *imagePath == "" {
		return errors.New("--image is required")
	}

	report, err := verifyImage(*imagePath)
	if err != nil {
		return err
	}
	fmt.Printf("Boot USB verified: path=%s size_mib=%d gpt=%v puqboot=%v\n",
		*imagePath, report.SizeBytes/(1024*1024), report.HasGPT, report.HasPUQBootLabel)
	return nil
}

type verifyReport struct {
	SizeBytes       int64
	HasGPT          bool
	HasPUQBootLabel bool
}

func verifyImage(path string) (verifyReport, error) {
	f, err := os.Open(path)
	if err != nil {
		return verifyReport{}, err
	}
	defer f.Close()

	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return verifyReport{}, err
	}
	if size < 16*1024*1024 {
		return verifyReport{}, fmt.Errorf("image too small (%d bytes)", size)
	}

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return verifyReport{}, err
	}

	probeLen := int64(8 * 1024 * 1024)
	if size < probeLen {
		probeLen = size
	}
	buf := make([]byte, probeLen)
	if _, err := io.ReadFull(f, buf); err != nil {
		return verifyReport{}, err
	}

	hasGPT := len(buf) >= gptHeaderOffset+len(gptSignature) &&
		string(buf[gptHeaderOffset:gptHeaderOffset+len(gptSignature)]) == gptSignature
	if !hasGPT {
		return verifyReport{}, errors.New("missing GPT header signature (EFI PART)")
	}

	hasLabel := bytes.Contains(buf, []byte(fatLabelMarker))
	if !hasLabel {
		return verifyReport{}, errors.New("missing PUQBOOT FAT32 label marker")
	}

	return verifyReport{
		SizeBytes:       size,
		HasGPT:          hasGPT,
		HasPUQBootLabel: hasLabel,
	}, nil
}

func runFlash(args []string) error {
	fs := flag.NewFlagSet("flash", flag.ContinueOnError)
	bootImg := fs.String("boot-img", "", "Path to Boot USB raw image")
	target := fs.String("target", "", "Target USB block device or output image path")
	osImg := fs.String("os-img", "", "Optional OS SquashFS/bundle image path")
	yes := fs.Bool("yes", false, "Skip interactive confirmation prompt")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *bootImg == "" || *target == "" {
		return errors.New("--boot-img and --target are required")
	}

	if _, err := verifyImage(*bootImg); err != nil {
		return fmt.Errorf("invalid boot image: %w", err)
	}

	if mounted, mountPoint := isTargetMounted(*target); mounted {
		return fmt.Errorf("refusing to write to mounted target %s (mounted at %s)", *target, mountPoint)
	}

	srcStat, err := os.Stat(*bootImg)
	if err != nil {
		return err
	}

	if !*yes {
		fmt.Printf("WARNING: This will overwrite %s with %s (%d MiB).\n",
			*target, *bootImg, srcStat.Size()/(1024*1024))
		fmt.Print("Type 'yes' to continue: ")
		reader := bufio.NewReader(os.Stdin)
		answer, _ := reader.ReadString('\n')
		if strings.TrimSpace(answer) != "yes" {
			return errors.New("aborted by user")
		}
	}

	if err := writeRawImage(*bootImg, *target); err != nil {
		return err
	}
	fmt.Printf("Wrote Boot USB image (%d MiB) to %s\n", srcStat.Size()/(1024*1024), *target)

	if *osImg != "" {
		osStat, err := os.Stat(*osImg)
		if err != nil {
			return fmt.Errorf("stat os image: %w", err)
		}
		fmt.Printf("Optional OS image detected (%s, %d MiB); partition 3 payload staging will be added in step 1A.4\n",
			*osImg, osStat.Size()/(1024*1024))
	}

	return nil
}

func writeRawImage(srcPath, dstPath string) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()

	dst, err := os.OpenFile(dstPath, os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	defer dst.Close()

	if _, err := io.CopyBuffer(dst, src, make([]byte, 1024*1024)); err != nil {
		return err
	}
	return dst.Sync()
}

func isTargetMounted(target string) (bool, string) {
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		resolved = target
	}

	data, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return false, ""
	}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		dev := fields[0]
		if dev == target || dev == resolved || strings.HasPrefix(dev, resolved) && strings.HasPrefix(resolved, "/dev/") {
			return true, fields[1]
		}
	}
	return false, ""
}

func printUsage() {
	fmt.Println("PUQ-NAS Boot USB CLI utility")
	fmt.Println("")
	fmt.Println("Usage:")
	fmt.Println("  puqnas-usb <command> [options]")
	fmt.Println("")
	fmt.Println("Commands:")
	fmt.Println("  flash     Write Boot USB image to target USB drive or image file")
	fmt.Println("  verify    Verify Boot USB GPT layout and PUQBOOT label")
	fmt.Println("  version   Print utility and embedded image versions")
}
