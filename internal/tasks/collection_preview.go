package tasks

import (
	"context"
	"database/sql"

	"fls-go/internal/operations"
)

func (s *Service) registerCollectionPreviews() error {
	for _, kind := range []string{"collections.create", "collections.update", "collections.delete", "collections.members.add", "collections.members.remove"} {
		if err := s.ops.RegisterPreview(kind, s.previewCollection); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) previewCollection(ctx context.Context, tx *sql.Tx, request operations.PreviewRequest) (operations.PreviewDetails, error) {
	if len(request.Versions) != 0 {
		return operations.PreviewDetails{}, ErrInvalid
	}
	id, revision := "", int64(0)
	if request.Kind == "collections.create" {
		if len(request.Targets) != 0 || len(request.Revisions) != 0 {
			return operations.PreviewDetails{}, ErrInvalid
		}
	} else {
		if len(request.Targets) != 1 || !validID(request.Targets[0]) || len(request.Revisions) != 1 {
			return operations.PreviewDetails{}, ErrInvalid
		}
		id, revision = request.Targets[0], request.Revisions[request.Targets[0]]
		if revision < 1 {
			return operations.PreviewDetails{}, ErrInvalid
		}
	}
	var input CollectionInput
	var members CollectionMembers
	var options any
	var err error
	switch request.Kind {
	case "collections.create", "collections.update":
		if err := previewOptions(request.Options, &input); err != nil {
			return operations.PreviewDetails{}, err
		}
		input, err = normalizeCollection(input)
		options = input
	case "collections.delete":
		err = previewOptions(request.Options, &struct{}{})
		options = struct{}{}
	case "collections.members.add", "collections.members.remove":
		if err := previewOptions(request.Options, &members); err != nil {
			return operations.PreviewDetails{}, err
		}
		members, err = normalizeMembers(members)
		options = members
	default:
		return operations.PreviewDetails{}, ErrUnsupported
	}
	if err != nil {
		return operations.PreviewDetails{}, err
	}
	intent, err := collectionIntent(request.Kind, id, revision, options)
	if err != nil {
		return operations.PreviewDetails{}, err
	}
	item := operations.PreviewItem{ID: id, Name: input.Name, Revision: revision, CanApply: true}
	effects := map[string]any{}
	if request.Kind != "collections.create" {
		collection, err := s.loadCollectionVersion(ctx, tx, id, revision)
		if err != nil {
			return operations.PreviewDetails{}, err
		}
		item.Name = collection.Name
		effects["collection"] = collection
		if request.Kind == "collections.delete" {
			effects["detached"], effects["tasks_retained"] = collection.TaskCount, true
		}
		if request.Kind == "collections.members.add" || request.Kind == "collections.members.remove" {
			items, err := s.memberCandidates(ctx, tx, id, members, request.Kind == "collections.members.add")
			if err != nil {
				return operations.PreviewDetails{}, err
			}
			effects["members"] = items
		}
	}
	if request.Kind == "collections.create" || request.Kind == "collections.update" {
		effects["name"], effects["remark"] = input.Name, input.Remark
	}
	return operations.PreviewDetails{Intent: intent, Items: []operations.PreviewItem{item}, Effects: effects}, nil
}
