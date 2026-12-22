package store

import (
	"errors"

	"github.com/Rycen7822/NeoWarp/platform/store/migrations"
)

var (
	ErrClosed          = errors.New("store: database is closed")
	ErrNotFound        = errors.New("store: record not found")
	ErrInvalidArgument = errors.New("store: invalid argument")

	ErrUnsupportedSchemaVersion = migrations.ErrUnknownSchemaVersion
)
