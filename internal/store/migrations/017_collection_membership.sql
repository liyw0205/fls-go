CREATE TRIGGER collections_member_insert AFTER INSERT ON tasks WHEN NEW.collection_id IS NOT NULL BEGIN
    UPDATE collections SET revision=revision+1,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=NEW.collection_id;
END;
CREATE TRIGGER collections_member_delete AFTER DELETE ON tasks WHEN OLD.collection_id IS NOT NULL BEGIN
    UPDATE collections SET revision=revision+1,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=OLD.collection_id;
END;
CREATE TRIGGER collections_member_update AFTER UPDATE OF collection_id ON tasks WHEN OLD.collection_id IS NOT NEW.collection_id BEGIN
    UPDATE collections SET revision=revision+1,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=OLD.collection_id OR id=NEW.collection_id;
END;
