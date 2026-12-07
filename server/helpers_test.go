package main

import (
	"context"
	"testing"

	"github.com/jmoiron/sqlx"
	"github.com/stretchr/testify/require"
)

// pushOne pushes a single mutation and requires it to succeed.
func pushOne(
	t *testing.T,
	db *sqlx.DB,
	password string,
	clientGroupId string,
	clientId string,
	id int64,
	name string,
	args map[string]interface{},
) {
	_, err := push(context.Background(), db, password, pushRequest{
		ClientGroupId: clientGroupId,
		Mutations: []mutation{
			{
				ClientId:  clientId,
				Id:        id,
				Name:      name,
				Args:      jsonEncode(args),
				Timestamp: 129289,
			},
		},
	})
	require.Nil(t, err)
}

func pullAll(t *testing.T, db *sqlx.DB, password string, clientGroupId string) pullResponse {
	var cookie int64 = 0
	pullResp, err := pull(context.Background(), db, password, pullRequest{
		PullVersion:   1,
		ClientGroupId: clientGroupId,
		Cookie:        &cookie,
	})
	require.Nil(t, err)
	return pullResp
}
