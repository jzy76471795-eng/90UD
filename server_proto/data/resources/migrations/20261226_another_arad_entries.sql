CREATE TABLE IF NOT EXISTS character_another_arad_entries (
    character_id BIGINT NOT NULL,
    day_number INT NOT NULL,
    entries INT NOT NULL CHECK (entries > 0),
    PRIMARY KEY (character_id, day_number),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
) ENGINE=InnoDB;
