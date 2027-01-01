// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package datasource

import (
	"testing"

	"cloud.google.com/go/spanner"
	"github.com/stretchr/testify/assert"
)

func TestNewDatabaseFromClient(t *testing.T) {
	ctx := t.Context()
	client, _ := spanner.NewClient(ctx, "")
	databaseID := databaseID()

	database := NewDatabaseFromClient(client, databaseID)

	assert.Equal(t, client, database.Client())
	assert.Equal(t, databaseID, database.DatabaseID())
}

func TestNewDatabase(t *testing.T) {
	ctx := t.Context()
	databaseID := databaseID()

	database, err := NewDatabase(ctx, databaseID, "../../testdata/serviceAccount.json", "")

	assert.NoError(t, err)
	assert.NotNil(t, database.Client())
	assert.Equal(t, databaseID, database.DatabaseID())
}

func TestNewDatabaseWithDatabaseRole(t *testing.T) {
	ctx := t.Context()
	databaseID := databaseID()

	database, err := NewDatabase(ctx, databaseID, "../../testdata/serviceAccount.json", "test_role")

	assert.NoError(t, err)
	assert.NotNil(t, database.Client())
	assert.Equal(t, databaseID, database.DatabaseID())
}

func TestNewDatabaseWithError(t *testing.T) {
	ctx := t.Context()
	databaseID := databaseID()

	database, err := NewDatabase(ctx, databaseID, "does not exist", "")

	assert.Error(t, err)
	assert.Nil(t, database)
}

func TestNewDatabaseWithNoCredentialsFilePath(t *testing.T) {
	ctx := t.Context()
	databaseID := databaseID()

	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "../../testdata/serviceAccount.json")

	database, err := NewDatabase(ctx, databaseID, "", "")

	assert.NoError(t, err)
	assert.NotNil(t, database.Client())
	assert.Equal(t, databaseID, database.DatabaseID())
}
