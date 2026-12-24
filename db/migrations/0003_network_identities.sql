-- Signing in through a remote access provider. docs/architecture/network-identity.md

-- For such an identity, provider is its name, subject is the realm, the kind and
-- the ID, with spaces between them, and secret is empty.
ALTER TABLE identities ADD COLUMN kind TEXT NOT NULL DEFAULT '' CHECK (kind IN ('', 'user', 'device'));
ALTER TABLE identities ADD COLUMN must_match TEXT NOT NULL DEFAULT ''; -- has to stay as it was when linked
ALTER TABLE identities ADD COLUMN shown_name TEXT NOT NULL DEFAULT ''; -- only to show, never to match
ALTER TABLE identities ADD COLUMN shown_email TEXT NOT NULL DEFAULT ''; -- only to show, never to match

-- The identity that a session began with. Empty for a password.
ALTER TABLE sessions ADD COLUMN provider TEXT NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN subject TEXT NOT NULL DEFAULT '';

-- What an admin chose. A provider without a row is off.
CREATE TABLE network_providers (
    provider TEXT PRIMARY KEY,
    enabled INTEGER NOT NULL CHECK (enabled IN (0, 1)),
    new_people TEXT NOT NULL CHECK (new_people IN ('refuse', 'ask', 'let_in')),
    realm TEXT NOT NULL -- the network that an admin confirmed
) STRICT;

-- People without an account: they wait for an admin, or were refused.
CREATE TABLE network_visitors (
    provider TEXT NOT NULL,
    subject TEXT NOT NULL, -- as in identities
    refused INTEGER NOT NULL CHECK (refused IN (0, 1)),
    kind TEXT NOT NULL CHECK (kind IN ('user', 'device')),
    must_match TEXT NOT NULL,
    shown_name TEXT NOT NULL,
    shown_email TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (provider, subject)
) STRICT;
