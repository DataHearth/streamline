-- library.Parse read the tail of a hyphenated title word as a release group
-- whenever only bracketed tags followed it, which is the shape the default
-- naming templates write: "Show (2020) - S02E04 - Savez-vous danser [2160p]"
-- recorded the group "vous danser", "Half-Time (2001) [1080p]" the group
-- "Time". A custom format on release_group then scored the file as a known,
-- non-preferred group and grabbed the same release again as an upgrade. The
-- parser is fixed, but a row keeps the group it was recorded with, renamed
-- files included.
--
-- Such a group runs from a dash of the title to the end of the name. It is
-- therefore the tail of its movie's or its episode's title, or, where the
-- show's title held the dash, it carries the episode number that followed
-- ("Half-Time S01E01" recorded "Time S01E01"), which no group does. Both are
-- cleared: an empty group is unknown, and a release_group format is then left
-- out of the comparison on both sides. A real group that happens to follow a
-- dash in its own title is cleared too, which costs no more than a file
-- adopted without one.
UPDATE `media_files` SET `release_group` = ''
WHERE `release_group` != ''
  AND (
    `release_group` GLOB '*[Ss][0-9][0-9][Ee][0-9][0-9]*'
    OR EXISTS (
      SELECT 1 FROM `episodes` AS `e`
      WHERE `e`.`id` = `media_files`.`episode_media_files`
        AND instr(lower(`e`.`title`), '-' || lower(`media_files`.`release_group`)) > 0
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
