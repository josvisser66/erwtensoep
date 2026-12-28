package main

import (
	"bytes"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"josvisser.nl/erwtensoep/internal/storage"
)

var passwordFile, sourcePasswordFile string

func addEncryptionFlags(cmd *cobra.Command, source bool) {
	cmd.Flags().BoolVar(&options.Encrypt, "encrypt", false, "Require an encrypted destination, creating it only in an empty repository")
	if source {
		cmd.Flags().StringVar(&sourcePasswordFile, "source-password-file", "", "Password file for an encrypted source (defaults to --password-file)")
	}
}

func repositoryPassword(cmd *cobra.Command, source bool) storage.Password {
	path, label := passwordFile, "Repository"
	if source {
		label = "Source repository"
		if sourcePasswordFile != "" {
			path = sourcePasswordFile
		}
	}
	return passwordInput(cmd, path, label)
}

func passwordInput(cmd *cobra.Command, path, label string) storage.Password {
	if path != "" {
		return func(bool) ([]byte, error) {
			return readPasswordFile(path, "repository")
		}
	}
	return promptedPassword(terminalPasswordPrompt(cmd, "repository"), "repository", label)
}

func readPasswordFile(path, subject string) ([]byte, error) {
	const limit = 64 << 10
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("%s password file: %w", subject, err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit {
		clear(data)
		return nil, fmt.Errorf("cannot read %s password file (maximum 64 KiB)", subject)
	}
	data = bytes.TrimSuffix(bytes.TrimSuffix(data, []byte("\n")), []byte("\r"))
	if len(data) == 0 {
		return nil, fmt.Errorf("%s password file is empty", subject)
	}
	return data, nil
}

func promptedPassword(prompt passwordPrompt, subject, label string) storage.Password {
	return func(create bool) ([]byte, error) {
		title := label
		if create {
			title = "New " + subject
		}
		password, err := prompt(title + " password: ")
		if err != nil || !create {
			return password, err
		}
		again, err := prompt("Confirm " + subject + " password: ")
		defer clear(again)
		if err != nil || !bytes.Equal(password, again) {
			clear(password)
			if err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("%s passwords do not match", subject)
		}
		return password, nil
	}
}

func init() {
	var next string
	var add bool
	c := &cobra.Command{Use: "passwd", Short: "Replace all repository passwords or add an independent recovery password", Args: cobra.NoArgs,
		Long: "Replace every password in the current header without rewriting archived data.\nUse --add to retain existing passwords. Protect all older copies of the header.",
		RunE: func(cmd *cobra.Command, args []string) error {
			return storage.RotatePassword(cmd.Context(), storage.WithContext(cmd.Context(), options.Storage), options.Password, passwordInput(cmd, next, "New repository"), add)
		}}
	c.Flags().StringVar(&next, "new-password-file", "", "Read the new password from this file")
	c.Flags().BoolVar(&add, "add", false, "Add a password and retain existing passwords (up to eight)")
	rootCmd.AddCommand(c)
}
