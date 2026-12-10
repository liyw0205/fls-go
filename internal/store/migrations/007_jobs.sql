ALTER TABLE jobs ADD COLUMN principal TEXT NOT NULL DEFAULT '';
ALTER TABLE jobs ADD COLUMN input_json TEXT NOT NULL DEFAULT '{}' CHECK(json_valid(input_json) AND json_type(input_json) = 'object');
ALTER TABLE jobs ADD COLUMN code TEXT NOT NULL DEFAULT '' CHECK(length(code) <= 64);
ALTER TABLE jobs ADD COLUMN message TEXT NOT NULL DEFAULT '' CHECK(length(message) <= 2048);
UPDATE jobs SET principal = coalesce((SELECT principal FROM operations WHERE id = jobs.operation_id),'');
CREATE UNIQUE INDEX jobs_principal_id ON jobs(principal,id);
CREATE INDEX jobs_principal_time ON jobs(principal,created_at DESC,id DESC);

CREATE TABLE job_submissions (
    principal TEXT NOT NULL CHECK(length(principal) > 0),
    operation_id TEXT NOT NULL,
    job_id TEXT NOT NULL UNIQUE,
    PRIMARY KEY(principal,operation_id),
    FOREIGN KEY(principal,operation_id) REFERENCES operations(principal,id) ON DELETE RESTRICT,
    FOREIGN KEY(principal,job_id) REFERENCES jobs(principal,id) ON DELETE RESTRICT
) STRICT;
INSERT INTO job_submissions SELECT principal,operation_id,id FROM jobs
WHERE principal != '' AND operation_id IN (SELECT operation_id FROM jobs GROUP BY operation_id HAVING count(*) = 1);
CREATE TRIGGER job_submissions_immutable BEFORE UPDATE ON job_submissions BEGIN
    SELECT RAISE(ABORT,'job submission identities are immutable');
END;
CREATE TRIGGER job_submissions_no_delete BEFORE DELETE ON job_submissions BEGIN
    SELECT RAISE(ABORT,'job submission identities belong to the original operation');
END;
CREATE TRIGGER jobs_submission_identity BEFORE UPDATE OF principal,operation_id,kind,resource_type,input_json ON jobs
WHEN EXISTS(SELECT 1 FROM job_submissions WHERE job_id=OLD.id) AND
    (NEW.principal IS NOT OLD.principal OR NEW.operation_id IS NOT OLD.operation_id OR
     NEW.kind IS NOT OLD.kind OR NEW.resource_type IS NOT OLD.resource_type OR NEW.input_json IS NOT OLD.input_json) BEGIN
    SELECT RAISE(ABORT,'submitted job intent is immutable');
END;
