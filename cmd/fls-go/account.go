package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/term"

	"fls-go/internal/app"
	"fls-go/internal/auth"
	"fls-go/internal/platform"
	"fls-go/internal/store"
)

type migrationInput struct {
	Current      string `json:"current_admin_token"`
	Username     string `json:"username"`
	Password     string `json:"password"`
	Confirmation string `json:"password_confirm"`
	Code         string `json:"code"`
}

func runAuth(ctx context.Context, args []string, input *os.File, out, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "migrate" {
		fmt.Fprintln(stderr, "usage: fls-go auth migrate [--data-dir PATH] [--input-stdin]")
		return 2
	}
	var configArgs []string
	stdin := false
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--input-stdin":
			if stdin {
				fmt.Fprintln(stderr, "duplicate input-stdin")
				return 2
			}
			stdin = true
		case "--data-dir":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "missing data-dir")
				return 2
			}
			configArgs = append(configArgs, "--data-dir", args[i+1])
			i++
		default:
			fmt.Fprintln(stderr, "invalid migration arguments")
			return 2
		}
	}
	if !stdin && !term.IsTerminal(int(input.Fd())) {
		fmt.Fprintln(stderr, "interactive migration requires a terminal; automation may use --input-stdin with private JSON input")
		return 2
	}
	cfg, err := app.ParseConfig(configArgs)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if err = migrateCredentials(ctx, cfg, input, out, stdin); err != nil {
		fmt.Fprintln(stderr, err)
		if errors.Is(err, platform.ErrBusy) {
			return 6
		}
		return 1
	}
	fmt.Fprintln(out, "Account credentials migrated. Old sessions and challenges are revoked; existing verification remains enabled.")
	return 0
}

func migrateCredentials(ctx context.Context, cfg app.Config, input *os.File, out io.Writer, stdin bool) error {
	if _, err := os.Stat(filepath.Join(cfg.DataDir, "data/panel.sqlite")); err != nil {
		return errors.New("existing panel database was not found")
	}
	lock, err := platform.AcquireLock(filepath.Join(cfg.DataDir, "instance.lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	root, err := os.OpenRoot(cfg.DataDir)
	if err != nil {
		return err
	}
	err = lock.Verify(root, "instance.lock")
	root.Close()
	if err != nil {
		return err
	}
	if cfg.InstallationRoot != "" {
		if err = platform.CheckInstallationReady(cfg.InstallationRoot); err != nil {
			return err
		}
	}
	db, err := store.Open(ctx, cfg.DataDir)
	if err != nil {
		return err
	}
	defer db.Close()
	service, err := auth.New(ctx, db, cfg.DataDir)
	if err != nil {
		return err
	}
	status, err := service.Status(ctx)
	if err != nil {
		return err
	}
	if status.Required {
		return auth.ErrSetupRequired
	}
	if !status.MigrationRequired {
		return auth.ErrInitialized
	}
	var value migrationInput
	readSecret := func(prompt string) (string, error) {
		fmt.Fprint(out, prompt)
		result := make(chan struct {
			data []byte
			err  error
		}, 1)
		go func() {
			data, err := term.ReadPassword(int(input.Fd()))
			result <- struct {
				data []byte
				err  error
			}{data, err}
		}()
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case got := <-result:
			fmt.Fprintln(out)
			return string(got.data), got.err
		}
	}
	if stdin {
		data, err := io.ReadAll(io.LimitReader(input, 16*1024+1))
		if err != nil || len(data) > 16*1024 {
			return auth.ErrInvalid
		}
		if err = decodeMigrationInput(data, &value); err != nil {
			return err
		}
	} else {
		state, err := term.GetState(int(input.Fd()))
		if err != nil {
			return err
		}
		defer term.Restore(int(input.Fd()), state)
		for _, field := range []struct {
			prompt string
			target *string
		}{
			{"Current admin token (hidden): ", &value.Current},
			{"Username (hidden): ", &value.Username},
			{"New password (hidden): ", &value.Password},
			{"Confirm password (hidden): ", &value.Confirmation},
		} {
			*field.target, err = readSecret(field.prompt)
			if err != nil {
				return err
			}
		}
	}
	if !auth.ValidUsername(value.Username) || !auth.ValidPassword(value.Password) || value.Password != value.Confirmation || value.Password == value.Current {
		return auth.ErrInvalid
	}
	credentials, err := service.Login(ctx, value.Current, false, "bearer")
	if err != nil {
		return err
	}
	if credentials.Challenge != nil {
		if !stdin {
			value.Code, err = readSecret("Verification code (hidden): ")
			if err != nil {
				return err
			}
		}
		credentials, err = service.Verify(ctx, credentials.Challenge.ID, value.Code)
		if err != nil {
			return err
		}
	}
	defer service.Logout(context.Background(), credentials.Token, "bearer")
	state, err := service.AuthState(ctx, credentials.Token, "bearer")
	if err != nil {
		return err
	}
	return service.MigrateAccount(ctx, credentials.Token, "bearer", value.Current, value.Username, value.Password, state.Revision)
}

func decodeMigrationInput(data []byte, value *migrationInput) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return auth.ErrInvalid
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return auth.ErrInvalid
	}
	return nil
}
