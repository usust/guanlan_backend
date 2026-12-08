UPDATE subtasks SET flag_text = '';
ALTER TABLE subtasks DROP COLUMN flag_hash;
DELETE FROM metadata WHERE key = 'flag_hmac_key';
