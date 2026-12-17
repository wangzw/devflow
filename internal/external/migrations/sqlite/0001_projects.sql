CREATE TABLE projects (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    repo_id INTEGER NOT NULL,
    name TEXT NOT NULL COLLATE NOCASE,
    target TEXT NOT NULL,
    baseline TEXT NOT NULL,
    clone TEXT NOT NULL,
    registered_at DATETIME NOT NULL
);

CREATE UNIQUE INDEX projects_repo_id ON projects (repo_id);
CREATE UNIQUE INDEX projects_name ON projects (name COLLATE NOCASE);

CREATE TABLE clones (
    project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    path TEXT NOT NULL,
    registered_by_user INTEGER NOT NULL,
    PRIMARY KEY (project_id, path)
);

CREATE UNIQUE INDEX clones_path ON clones (path);
