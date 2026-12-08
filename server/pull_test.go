package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A client that pulled a day before it was soft-deleted gets a del for it in
// its next pull, so its view matches a full pull, which leaves the day out.
func TestPullDeletesSoftDeletedDay(t *testing.T) {
	db := setUpDb(t)
	clientGroupId := "cg-pull-deleted-day"
	keptDayId := "day-kept"
	deletedDayId := "day-deleted"

	pushOne(t, db, "test", clientGroupId, "client0", 1, "addDay", map[string]interface{}{
		"id": keptDayId, "date": "2024-09-05",
	})
	pushOne(t, db, "test", clientGroupId, "client0", 2, "addDay", map[string]interface{}{
		"id": deletedDayId, "date": "2024-09-06",
	})
	before := pullAll(t, db, "test", clientGroupId)
	require.Len(t, before.Patch, 2)

	softDeleteDay(t, db, deletedDayId)

	resp, err := pull(context.Background(), db, "test", pullRequest{
		PullVersion:   1,
		ClientGroupId: clientGroupId,
		Cookie:        &before.Cookie,
	})
	require.NoError(t, err)
	assert.Equal(t, before.Cookie+1, resp.Cookie)
	assert.Equal(t, []interface{}{
		patchOperationDel{Op: "del", Key: "day/" + deletedDayId},
	}, resp.Patch)
	assert.Empty(t, resp.LastMutationIdChanges)

	// A full pull just leaves it out.
	full := pullAll(t, db, "test", clientGroupId)
	require.Len(t, full.Patch, 1)
	assert.Equal(t, "day/"+keptDayId, full.Patch[0].(patchOperationPut).Key)
}
