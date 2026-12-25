package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestMessagesOfOneMillisecondKeepTheRoomsOrder(t *testing.T) {
	var r roomTimes
	assert.EqualValues(t, 10_000, r.next("c", 10_000, 1))
	assert.EqualValues(t, 10_001, r.next("c", 10_000, 1), "same millisecond")
	assert.EqualValues(t, 10_002, r.next("c", 9_999, 3), "slightly behind the room; three posts")
	assert.EqualValues(t, 10_005, r.next("c", 10_003, 1), "after the last of the three")
	assert.EqualValues(t, 10_000, r.next("other", 10_000, 1), "channels are separate")
	assert.EqualValues(t, 20_000, r.next("c", 20_000, 1), "a later message keeps its time")
	assert.EqualValues(t, 5_000, r.next("c", 5_000, 1), "an imported one too")
	assert.EqualValues(t, 5_001, r.next("c", 5_000, 1))
}
