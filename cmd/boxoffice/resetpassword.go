package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/crypto/bcrypt"

	"github.com/yeixio/boxoffice/internal/config"
	"github.com/yeixio/boxoffice/internal/store"
)

// resetPassword is "boxoffice reset-password": the way back in for an admin
// who forgot their password. It reads the new password from standard input,
// so it isn't left in the shell's history or the process list:
//
//	kubectl exec -i deploy/boxoffice -- boxoffice reset-password
//
// It works while the server runs. Other flags (--data, --database-url) say
// which database, the same as for the server.
func resetPassword() error {
	cfg, err := config.Load(os.Args[2:])
	if err != nil {
		return err
	}
	ctx := context.Background()
	dsn, err := store.Follow(ctx, cfg.Database())
	if err != nil {
		return err
	}
	db, err := store.Open(dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	u, err := db.FirstUser(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return errors.New("Box Office has no admin yet; open it in a browser to make one")
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "New password for %s (at least 8 characters), then Enter: ", u.Username)
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return errors.New("no password given; pass it on standard input (kubectl exec -i)")
	}
	pw := strings.TrimRight(line, "\r\n")
	if len(pw) < 8 {
		return errors.New("the password needs at least 8 characters")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	if err := db.SetPassword(ctx, u.ID, string(hash)); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "\nDone. Sign in as %q with the new password.\n", u.Username)
	return nil
}
