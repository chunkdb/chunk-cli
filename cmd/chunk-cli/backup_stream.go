package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
)

func streamBackup(client *chunkclient.Client, stdout io.Writer, opts statementOptions) error {
	if opts.out == "" {
		return errors.New("BACKUP STREAM needs an output file; use backup --stream <file> or --out <file> BACKUP STREAM")
	}
	if opts.hasIn() || opts.blocks || opts.newPasswordFile != "" {
		return errors.New("BACKUP STREAM takes an output file, connection options and --json")
	}
	file, err := os.CreateTemp(filepath.Dir(opts.out), ".chunk-cli-backup-*")
	if err != nil {
		return fmt.Errorf("create temporary backup beside %s: %w", opts.out, err)
	}
	defer os.Remove(file.Name())
	defer file.Close()

	info, err := client.ReceiveBackup(file)
	if err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync backup for %s: %w", opts.out, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close backup for %s: %w", opts.out, err)
	}
	if err := os.Rename(file.Name(), opts.out); err != nil {
		return fmt.Errorf("publish backup to %s: %w", opts.out, err)
	}
	if opts.json {
		return writeJSON(stdout, orderedMap{{"file", opts.out}, {"bytes", info.Bytes}, {"tables", info.Tables}, {"files", info.Files}})
	}
	_, err = fmt.Fprintf(stdout, "wrote %d bytes to %s\n", info.Bytes, opts.out)
	return err
}
