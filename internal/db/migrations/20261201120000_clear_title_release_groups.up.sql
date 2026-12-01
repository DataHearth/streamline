-- library.Parse read the tail of a hyphenated title word as a release group
-- whenever only bracketed tags followed it, which is the shape the default
-- naming templates write: "Show (2020) - S02E04 - Savez-vous danser [2160p]"
-- recorded the group "vous danser", "Half-Time (2001) [1080p]" the group
-- "Time". A custom format on release_group then scored the file as a known,
-- non-preferred group and grabbed the same release again as an upgrade. The
-- parser is fixed, but a row keeps the group it was recorded with, renamed
-- files included.
--
-- Every such group is the tail of a hyphenated word of the title the file was
-- named after, so a video file whose group follows a dash in its episode's
-- title, its show's or its movie's is cleared: an empty group is unknown, and
-- a release_group format is then left out of the comparison on both sides. A
-- real group that happens to follow a dash in its own title is cleared too,
-- which costs no more than a file adopted without one.
UPDATE `media_files` SET `release_group` = ''
WHERE `release_group` IS NOT NULL AND `release_group` != ''
  AND (
    EXISTS (
      SELECT 1 FROM `episodes` AS `e`
      JOIN `seasons` AS `se` ON `se`.`id` = `e`.`season_episodes`
      JOIN `tv_shows` AS `s` ON `s`.`id` = `se`.`tv_show_seasons`
      WHERE `e`.`id` = `media_files`.`episode_media_files`
        AND (
          instr(lower(`e`.`title`), '-' || lower(`media_files`.`release_group`)) > 0
          OR instr(lower(`s`.`title`), '-' || lower(`media_files`.`release_group`)) > 0
        )
    )
    OR EXISTS (
      SELECT 1 FROM `movies` AS `m`
      WHERE `m`.`id` = `media_files`.`movie_media_files`
        AND (
          instr(lower(`m`.`title`), '-' || lower(`media_files`.`release_group`)) > 0
          OR instr(lower(`m`.`original_title`), '-' || lower(`media_files`.`release_group`)) > 0
        )
    )
  );
