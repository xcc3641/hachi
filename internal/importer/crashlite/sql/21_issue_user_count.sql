UPDATE issues i SET user_count = u.n
FROM (SELECT issue_id, count(*) AS n FROM issue_users GROUP BY issue_id) u
WHERE u.issue_id = i.id AND i.legacy_id IS NOT NULL AND i.user_count <> u.n
