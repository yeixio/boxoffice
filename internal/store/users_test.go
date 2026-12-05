package store_test

import (
	"context"
	"testing"

	"github.com/yeixio/boxoffice/internal/store/storetest"
)

// An admin's name is found whatever its capitals: "Mike" signs in as "mike".
func TestUserByNameIgnoresCase(t *testing.T) {
	ctx := context.Background()
	st := storetest.Open(t)
	u, err := st.CreateUser(ctx, "mike", "hash")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"mike", "Mike", "MIKE"} {
		got, err := st.UserByName(ctx, name)
		if err != nil || got.ID != u.ID {
			t.Errorf("%q found %+v: %v", name, got, err)
		}
	}
	if _, err := st.UserByName(ctx, "mik"); err == nil {
		t.Error("a different name was found")
	}
}
