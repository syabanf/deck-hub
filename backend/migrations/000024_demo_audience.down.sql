-- IF EXISTS on the table too: the test suite runs every down against an empty
-- database before it builds the schema.
ALTER TABLE IF EXISTS demos DROP COLUMN IF EXISTS audience;
