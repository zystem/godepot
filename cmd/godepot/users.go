package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"

	"github.com/zystem/godepot/internal/audit"
	"github.com/zystem/godepot/internal/settings"
)

// The users file is read at start, and again when its contents change (looked at with the settings, every two seconds) or on SIGHUP.

// readUsers reads the file of the settings and checks it.
func (a *app) readUsers() (*settings.Users, [sha256.Size]byte, error) {
	b, err := os.ReadFile(a.cfg.UsersFile) // #nosec G304 G703 -- the path is the operator's own setting
	if err != nil {
		return nil, [sha256.Size]byte{}, fmt.Errorf("GODEPOT_USERS_FILE: %w", err)
	}
	u, err := settings.ParseUsers(bytes.NewReader(b))
	if err != nil {
		return nil, [sha256.Size]byte{}, fmt.Errorf("%s: %w", a.cfg.UsersFile, err)
	}
	return u, sha256.Sum256(b), nil
}

func kinds(u *settings.Users) map[string]string {
	out := map[string]string{}
	for name, x := range u.Users {
		out[name] = "user"
		if x.Robot {
			out[name] = "robot"
		}
	}
	return out
}

// applyUsers reads the file and, when its contents are new, makes the accounts and takes its hashes and rights into use. A file that is not right changes nothing.
func (a *app) applyUsers(ctx context.Context) error {
	if a.cfg.UsersFile == "" {
		return nil
	}
	u, sum, err := a.readUsers()
	if err != nil {
		return err
	}
	a.usersMu.Lock()
	defer a.usersMu.Unlock()
	if a.srv.Users() != nil && sum == a.usersSum {
		return nil
	}
	if err := a.auth.SyncFile(ctx, kinds(u)); err != nil {
		return fmt.Errorf("%s: %w", a.cfg.UsersFile, err)
	}
	a.srv.SetUsers(u)
	a.usersSum = sum
	a.audit.Record(ctx, audit.Event{Actor: "users-file", Action: "users.apply", Result: audit.OK, Detail: fmt.Sprintf("%d accounts, %d groups", len(u.Users), len(u.Groups))})
	return nil
}
