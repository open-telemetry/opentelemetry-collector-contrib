// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package datasource // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/googlecloudspannerreceiver/internal/datasource"

import (
	"context"
	"os"

	"cloud.google.com/go/spanner"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/option"
)

type Database struct {
	client     *spanner.Client
	databaseID *DatabaseID
}

func (database *Database) Client() *spanner.Client {
	return database.client
}

func (database *Database) DatabaseID() *DatabaseID {
	return database.databaseID
}

func NewDatabase(ctx context.Context, databaseID *DatabaseID, credentialsFilePath, databaseRole string) (*Database, error) {
	var opts []option.ClientOption

	if credentialsFilePath != "" {
		credentialsJSON, err := os.ReadFile(credentialsFilePath)
		if err != nil {
			return nil, err
		}
		creds, err := google.CredentialsFromJSONWithType(ctx, credentialsJSON, google.ServiceAccount, spanner.Scope)
		if err != nil {
			return nil, err
		}
		opts = append(opts, option.WithCredentials(creds))
	}

	// Fallback to Application Default Credentials(https://google.aip.dev/auth/4110)
	client, err := spanner.NewClientWithConfig(ctx, databaseID.ID(), spanner.ClientConfig{DatabaseRole: databaseRole}, opts...)
	if err != nil {
		return nil, err
	}

	return NewDatabaseFromClient(client, databaseID), nil
}

func NewDatabaseFromClient(client *spanner.Client, databaseID *DatabaseID) *Database {
	return &Database{
		client:     client,
		databaseID: databaseID,
	}
}
