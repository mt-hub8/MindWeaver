ALTER TABLE collections
    ADD COLUMN creation_name TEXT
    CHECK (
        creation_name IS NULL
        OR length(trim(creation_name)) BETWEEN 1 AND 1024
    );

UPDATE collections
SET creation_name = name
WHERE creation_name IS NULL;
