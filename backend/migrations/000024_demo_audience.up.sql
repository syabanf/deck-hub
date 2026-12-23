-- Who a demo is for: external (may be shown to a client) or internal.
--
-- The interface labels this "Category". It is a new column and not a reuse of
-- `category`, because that one already holds the area of work ("Shopfloor",
-- "Human Resources") and overwriting it would throw that away.
--
-- Existing demos start empty, meaning nobody has decided. Defaulting them to
-- external would declare every one of them safe to show a client.
ALTER TABLE demos ADD COLUMN IF NOT EXISTS audience TEXT NOT NULL DEFAULT ''
    CHECK (audience IN ('', 'external', 'internal'));
