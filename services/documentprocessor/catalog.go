package documentprocessor

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/guillermo/paperless-ai/clients/paperless"
)

// MetadataCatalog safely resolves and creates shared Paperless metadata.
// Its lock prevents concurrent processors from creating duplicate objects.
type MetadataCatalog struct {
	mu             sync.Mutex
	client         Paperless
	correspondents []paperless.NamedObject
	documentTypes  []paperless.NamedObject
}

// NewMetadataCatalog creates a shared catalog from the current Paperless lists.
func NewMetadataCatalog(client Paperless, correspondents, documentTypes []paperless.NamedObject) *MetadataCatalog {
	return &MetadataCatalog{client: client, correspondents: append([]paperless.NamedObject(nil), correspondents...), documentTypes: append([]paperless.NamedObject(nil), documentTypes...)}
}

// ResolveOrCreate reuses the best existing name or creates one missing object.
func (c *MetadataCatalog) ResolveOrCreate(ctx context.Context, kind, name string) (paperless.NamedObject, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	name = strings.TrimSpace(name)
	if name == "" {
		return paperless.NamedObject{}, fmt.Errorf("empty %s name", kind)
	}
	objects, err := c.objects(kind)
	if err != nil {
		return paperless.NamedObject{}, err
	}
	if object, ok := BestNamedObject(*objects, name); ok {
		return object, nil
	}
	created, err := c.client.CreateNamedObject(ctx, kind, name)
	if err != nil {
		return paperless.NamedObject{}, err
	}
	*objects = append(*objects, created)
	return created, nil
}

// Names returns a stable snapshot of the current catalog names for prompting.
func (c *MetadataCatalog) Names(kind string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	objects, err := c.objects(kind)
	if err != nil {
		return nil
	}
	names := make([]string, len(*objects))
	for i, object := range *objects {
		names[i] = object.Name
	}
	return names
}

func (c *MetadataCatalog) objects(kind string) (*[]paperless.NamedObject, error) {
	switch kind {
	case "correspondents":
		return &c.correspondents, nil
	case "document_types":
		return &c.documentTypes, nil
	default:
		return nil, fmt.Errorf("unsupported metadata kind %q", kind)
	}
}
