package database

import (
	scrypt "github.com/elithrar/simple-scrypt"

	"github.com/cloudlink-omega/storage/pkg/types"
)

// VerifyPassword checks the given plaintext password against the user's stored
// scrypt password hash. It mirrors how the login handlers of this module verify
// passwords.
func (d *Database) VerifyPassword(user *types.User, password string) bool {
	if user == nil || user.Password == "" {
		return false
	}
	return scrypt.CompareHashAndPassword([]byte(user.Password), []byte(password)) == nil
}

// HashPassword hashes a plaintext password using the same scrypt parameters as
// the registration flow of this module.
func (d *Database) HashPassword(password string) (string, error) {
	hash, err := scrypt.GenerateFromPassword([]byte(password), scrypt.DefaultParams)
	if err != nil {
		return "", err
	}
	return string(hash), nil
}
