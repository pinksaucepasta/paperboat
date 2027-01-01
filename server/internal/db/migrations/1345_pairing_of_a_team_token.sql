-- +goose Up
-- What an install command or a setup comes from: a signed-in person, an API token or a recipe (auth.Origin). The computer's
-- pb session keeps its limits and ends with it, and a team's token adds a machine that belongs to the team. NULL is unknown
-- and gets no installation.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.user_machine_pairings 
 ADD COLUMN origin text,
 ADD COLUMN api_token_id text,
 ADD COLUMN recipe_id text;
ALTER TABLE paperboat.user_machine_pairings ADD CONSTRAINT user_machine_pairings_origin_check CHECK (CASE origin
 WHEN 'person' THEN api_token_id IS NULL AND recipe_id IS NULL WHEN 'api_token' THEN api_token_id IS NOT NULL AND recipe_id IS NULL
 WHEN 'recipe' THEN recipe_id IS NOT NULL AND api_token_id IS NULL ELSE origin IS NULL AND api_token_id IS NULL AND recipe_id IS NULL END) NOT VALID;
ALTER TABLE paperboat.user_machine_pairings ADD CONSTRAINT user_machine_pairings_recipe_id_fkey
 FOREIGN KEY (recipe_id) REFERENCES paperboat.recipes(id) ON DELETE CASCADE NOT VALID;
ALTER TABLE paperboat.user_machine_pairings ADD CONSTRAINT user_machine_pairings_api_token_id_fkey
 FOREIGN KEY (api_token_id) REFERENCES paperboat.api_tokens(id) ON DELETE CASCADE NOT VALID;
CREATE INDEX user_machine_pairings_api_token ON paperboat.user_machine_pairings(api_token_id) WHERE api_token_id IS NOT NULL;

-- +goose StatementBegin
-- A token's open install commands end with it, whoever revokes it: a person, an admin, a team they leave, an operator.
CREATE FUNCTION paperboat.end_api_token_pairings() RETURNS trigger
 LANGUAGE plpgsql SET search_path TO 'paperboat', 'pg_catalog' AS $$
BEGIN
 UPDATE user_machine_pairings SET installation_state='cancelled',state='expired',cancelled_at=now(),expires_at=least(expires_at,now()),updated_at=now()
  WHERE api_token_id=NEW.id AND installation_state IN ('awaiting_bootstrap','awaiting_approval','failed_retryable');
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER end_api_token_pairings AFTER UPDATE OF revoked_at ON paperboat.api_tokens
 FOR EACH ROW WHEN (OLD.revoked_at IS NULL AND NEW.revoked_at IS NOT NULL) EXECUTE FUNCTION paperboat.end_api_token_pairings();

-- +goose Down
DROP TRIGGER end_api_token_pairings ON paperboat.api_tokens;
DROP FUNCTION paperboat.end_api_token_pairings();
ALTER TABLE paperboat.user_machine_pairings DROP COLUMN api_token_id, DROP COLUMN recipe_id, DROP COLUMN origin;
