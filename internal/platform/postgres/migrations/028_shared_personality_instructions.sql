-- NULL inherits the channel instructions used by existing personality channels.
-- An explicitly saved empty string clears shared guidance without changing the base identity.
ALTER TABLE chatxo.ai_channel_settings ADD COLUMN shared_instructions text
    CHECK (octet_length(shared_instructions) <= 32768);
