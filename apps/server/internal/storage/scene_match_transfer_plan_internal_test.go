package storage

import (
	"reflect"
	"testing"
)

func TestSceneMatchTransferPairsRejectAmbiguousBlobOwnership(t *testing.T) {
	t.Parallel()
	blobs := []SceneMatchTransferBlob{
		{"a", []string{"source-1", "source-2"}, []string{"target-1"}},
		{"b", []string{"source-3"}, []string{"target-2", "target-3"}},
		{"c", []string{"source-4"}, []string{"target-4"}},
		{"d", []string{"source-4"}, []string{"target-4"}},
		{"e", []string{"source-1"}, []string{"target-5"}},
	}
	got, ambiguous := pairSceneTransferBlobs(blobs)
	want := []SceneMatchTransferPair{{"source-4", "target-4", []string{"c", "d"}}}
	if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(ambiguous, []SceneMatchTransferBlob{blobs[0], blobs[1], blobs[4]}) {
		t.Fatalf("pairs = %+v, ambiguous = %+v", got, ambiguous)
	}
}
