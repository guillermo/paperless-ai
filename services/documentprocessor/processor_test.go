package documentprocessor

import (
	"context"
	"sync"
	"testing"

	"github.com/guillermo/paperless-ai/clients/paperless"
	"github.com/guillermo/paperless-ai/services/documentanalyzer"
)

func TestBestNamedObjectReusesDiacriticEquivalentName(t *testing.T) {
	objects := []paperless.NamedObject{{ID: 7, Name: "María Example"}}
	object, ok := BestNamedObject(objects, "Maria Example")
	if !ok || object.ID != 7 {
		t.Fatalf("object=%#v ok=%v", object, ok)
	}
}

type catalogClient struct {
	mu      sync.Mutex
	creates int
}

func (c *catalogClient) Document(context.Context, int) (documentanalyzer.Document, error) {
	return documentanalyzer.Document{}, nil
}
func (c *catalogClient) UpdateDocument(context.Context, int, map[string]any) error { return nil }
func (c *catalogClient) CreateNamedObject(_ context.Context, _ string, name string) (paperless.NamedObject, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.creates++
	return paperless.NamedObject{ID: 9, Name: name}, nil
}

func TestMetadataCatalogCreatesMissingNameOnce(t *testing.T) {
	client := &catalogClient{}
	catalog := NewMetadataCatalog(client, nil, nil)
	var wait sync.WaitGroup
	for range 2 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			object, err := catalog.ResolveOrCreate(context.Background(), "correspondents", "Example Utility GmbH")
			if err != nil || object.ID != 9 {
				t.Errorf("object=%#v err=%v", object, err)
			}
		}()
	}
	wait.Wait()
	if client.creates != 1 {
		t.Fatalf("creates=%d", client.creates)
	}
}

func TestBestNamedObjectRejectsAmbiguousTypo(t *testing.T) {
	objects := []paperless.NamedObject{{ID: 1, Name: "Invoice A"}, {ID: 2, Name: "Invoice B"}}
	if object, ok := BestNamedObject(objects, "Invoice C"); ok {
		t.Fatalf("unexpected ambiguous match %#v", object)
	}
}
