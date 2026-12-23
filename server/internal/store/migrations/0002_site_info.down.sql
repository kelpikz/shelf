-- Loses every Site name and description.
ALTER TABLE sites DROP COLUMN description;
ALTER TABLE sites DROP COLUMN name;
