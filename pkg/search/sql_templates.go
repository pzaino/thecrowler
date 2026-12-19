// Package search implements the search functionality for TheCrowler.
package search

// Base query used for SearchIndex search.
var sqlSearchIndexBody = `
SELECT
    source_uid,
    title,
    page_url,
    summary,
    detected_type,
    detected_lang,
    content
FROM (
    SELECT
        COALESCE(s.source_uid, '') AS source_uid,
        si.title,
        si.page_url,
        si.summary,
        si.detected_type,
        si.detected_lang,
        wo.object_content AS content,
        MIN(si.created_at) AS created_at,
        MIN(si.index_id) AS index_id,
        MIN(wo.object_id) AS order_object_id
    FROM
        SearchIndex si
    LEFT JOIN
        WebObjectsIndex woi ON si.index_id = woi.index_id
    LEFT JOIN
        WebObjects wo ON woi.object_id = wo.object_id
    LEFT JOIN
        KeywordIndex ki ON si.index_id = ki.index_id
    LEFT JOIN
        Keywords k ON ki.keyword_id = k.keyword_id
    LEFT JOIN
        SourceSearchIndex ssi ON si.index_id = ssi.index_id
    LEFT JOIN
        Sources s ON ssi.source_id = s.source_id
    WHERE
`

// Same as above but without returning content.
var sqlSearchIndexBodyNoContent = `
SELECT
    source_uid,
    title,
    page_url,
    summary,
    detected_type,
    detected_lang,
    content
FROM (
    SELECT
        COALESCE(s.source_uid, '') AS source_uid,
        si.title,
        si.page_url,
        si.summary,
        si.detected_type,
        si.detected_lang,
        '' AS content,
        MIN(si.created_at) AS created_at,
        MIN(si.index_id) AS index_id,
        MIN(wo.object_id) AS order_object_id
    FROM
        SearchIndex si
    LEFT JOIN
        WebObjectsIndex woi ON si.index_id = woi.index_id
    LEFT JOIN
        WebObjects wo ON woi.object_id = wo.object_id
    LEFT JOIN
        KeywordIndex ki ON si.index_id = ki.index_id
    LEFT JOIN
        Keywords k ON ki.keyword_id = k.keyword_id
    LEFT JOIN
        SourceSearchIndex ssi ON si.index_id = ssi.index_id
    LEFT JOIN
        Sources s ON ssi.source_id = s.source_id
    WHERE
`

var sqlScreenshotBody = `
SELECT
    source_uid,
    screenshot_link,
    created_at,
    last_updated_at,
    type,
    format,
    width,
    height,
    byte_size
FROM (
    SELECT DISTINCT
        COALESCE(src.source_uid, '') AS source_uid,
        s.screenshot_link,
        s.created_at,
        s.last_updated_at,
        s.type,
        s.format,
        s.width,
        s.height,
        s.byte_size
    FROM
        Screenshots AS s
    JOIN
        SearchIndex AS si ON s.index_id = si.index_id
    LEFT JOIN
        KeywordIndex ki ON si.index_id = ki.index_id
    LEFT JOIN
        Keywords k ON ki.keyword_id = k.keyword_id
    LEFT JOIN
        SourceSearchIndex ssi ON si.index_id = ssi.index_id
    LEFT JOIN
        Sources src ON ssi.source_id = src.source_id
    WHERE
        s.screenshot_link != '' AND s.screenshot_link IS NOT NULL AND
`

var sqlWebObjectsBody = `
SELECT
    source_uid,
    object_link,
    created_at,
    last_updated_at,
    object_type,
    object_hash,
    object_content,
    object_html,
    details
FROM (
    SELECT
        COALESCE(s.source_uid, '') AS source_uid,
        wo.object_link,
        wo.created_at,
        wo.last_updated_at,
        wo.object_type,
        wo.object_hash,
        wo.object_content,
        wo.object_html,
        wo.details,
        MIN(wo.object_id) AS object_id
    FROM
        WebObjects AS wo
    JOIN
        WebObjectsIndex AS woi ON wo.object_id = woi.object_id
    JOIN
        SearchIndex AS si ON woi.index_id = si.index_id
    LEFT JOIN
        KeywordIndex ki ON si.index_id = ki.index_id
    LEFT JOIN
        Keywords k ON ki.keyword_id = k.keyword_id
    LEFT JOIN
        SourceSearchIndex ssi ON si.index_id = ssi.index_id
    LEFT JOIN
        Sources s ON ssi.source_id = s.source_id
    WHERE
        wo.object_link != '' AND wo.object_link IS NOT NULL AND
`

var sqlWebObjectsBySourceID = `
WITH source_associations AS (
    SELECT DISTINCT
        COALESCE(s.source_uid, '') AS source_uid,
        si.page_url,
        wo.object_id,
        si.index_id,
        wo.created_at
    FROM
        WebObjects AS wo
    JOIN
        WebObjectsIndex AS woi ON wo.object_id = woi.object_id
    JOIN
        SearchIndex AS si ON woi.index_id = si.index_id
    JOIN
        SourceSearchIndex AS ssi ON woi.index_id = ssi.index_id
    JOIN
        Sources AS s ON ssi.source_id = s.source_id
    WHERE
        ssi.source_id = $1
    ORDER BY
        wo.created_at DESC,
        wo.object_id DESC,
        si.index_id DESC
    LIMIT $2 OFFSET $3
),
bounded_associations AS (
    SELECT
        source_uid,
        page_url,
        object_id,
        index_id,
        created_at,
        ROW_NUMBER() OVER (
            ORDER BY created_at DESC, object_id DESC, index_id DESC
        ) AS page_position,
        COUNT(*) OVER () AS association_count
    FROM
        source_associations
),
page_associations AS (
    SELECT
        source_uid,
        page_url,
        object_id,
        index_id,
        created_at,
        association_count
    FROM
        bounded_associations
    WHERE
        page_position < $2
)
SELECT
    pa.source_uid,
    pa.page_url,
    wo.object_link,
    pa.created_at,
    wo.last_updated_at,
    wo.object_type,
    wo.object_hash,
    wo.object_content,
    wo.object_html,
    wo.details,
    (pa.association_count >= $2) AS has_more
FROM
    page_associations AS pa
JOIN
    WebObjects AS wo ON wo.object_id = pa.object_id
ORDER BY
    pa.created_at DESC,
    pa.object_id DESC,
    pa.index_id DESC;
`

var sqlWebObjectsBySourceUID = `
WITH source_associations AS (
    SELECT DISTINCT
        s.source_uid,
        si.page_url,
        wo.object_id,
        si.index_id,
        wo.created_at
    FROM
        WebObjects AS wo
    JOIN
        WebObjectsIndex AS woi ON wo.object_id = woi.object_id
    JOIN
        SearchIndex AS si ON woi.index_id = si.index_id
    JOIN
        SourceSearchIndex AS ssi ON woi.index_id = ssi.index_id
    JOIN
        Sources AS s ON ssi.source_id = s.source_id
    WHERE
        s.source_uid = $1
    ORDER BY
        wo.created_at DESC,
        wo.object_id DESC,
        si.index_id DESC
    LIMIT $2 OFFSET $3
),
bounded_associations AS (
    SELECT
        source_uid,
        page_url,
        object_id,
        index_id,
        created_at,
        ROW_NUMBER() OVER (
            ORDER BY created_at DESC, object_id DESC, index_id DESC
        ) AS page_position,
        COUNT(*) OVER () AS association_count
    FROM
        source_associations
),
page_associations AS (
    SELECT
        source_uid,
        page_url,
        object_id,
        index_id,
        created_at,
        association_count
    FROM
        bounded_associations
    WHERE
        page_position < $2
)
SELECT
    pa.source_uid,
    pa.page_url,
    wo.object_link,
    pa.created_at,
    wo.last_updated_at,
    wo.object_type,
    wo.object_hash,
    wo.object_content,
    wo.object_html,
    wo.details,
    (pa.association_count >= $2) AS has_more
FROM
    page_associations AS pa
JOIN
    WebObjects AS wo ON wo.object_id = pa.object_id
ORDER BY
    pa.created_at DESC,
    pa.object_id DESC,
    pa.index_id DESC;
`

var sqlSourceUIDByName = `
SELECT source_uid, name, url
FROM Sources
WHERE LOWER(name) = LOWER($1)
ORDER BY source_id
LIMIT $2 OFFSET $3;
`

var sqlSourceUIDByURL = `
SELECT source_uid, name, url
FROM Sources
WHERE LOWER(url) = LOWER($1)
ORDER BY source_id
LIMIT $2 OFFSET $3;
`

var sqlScrapedDataBody = `
SELECT
    source_id,
    source_uid,
    url,
    collected_at,
    scraped_data
FROM (
    SELECT
        ss.source_id,
        COALESCE(s.source_uid, '') AS source_uid,
        si.page_url AS url,
        sd.last_updated_at AS collected_at,
        sd.details->'scraped_data' AS scraped_data,
        MIN(sd.object_id) AS order_object_id
    FROM
        WebObjects AS sd
    JOIN
        WebObjectsIndex AS woi ON sd.object_id = woi.object_id
    JOIN
        SearchIndex AS si ON woi.index_id = si.index_id
    LEFT JOIN
        KeywordIndex ki ON si.index_id = ki.index_id
    LEFT JOIN
        Keywords k ON ki.keyword_id = k.keyword_id
    LEFT JOIN
        SourceSearchIndex ss ON si.index_id = ss.index_id
    LEFT JOIN
        Sources s ON ss.source_id = s.source_id
    WHERE
        si.page_url != '' AND si.page_url IS NOT NULL AND
`

var sqlCorrelatedSitesBody = `
WITH PartnerSources AS (
    SELECT * FROM find_correlated_sources_by_domain($1)
),
WhoisAndSSLInfo AS (
    SELECT
        ps.source_id,
        COALESCE(s.source_uid, '') AS source_uid,
        ps.url,
        ni.netinfo_id,
        hi.httpinfo_id,
        ni.created_at,
        ni.details->'whois' AS whois_info,
        hi.details->'ssl_info' AS ssl_info
    FROM
        PartnerSources ps
    JOIN
        SourceSearchIndex ssi ON ps.source_id = ssi.source_id
    JOIN
        Sources s ON ps.source_id = s.source_id
    LEFT JOIN
        NetInfoIndex nii ON ssi.index_id = nii.index_id
    LEFT JOIN
        NetInfo ni ON nii.netinfo_id = ni.netinfo_id
    LEFT JOIN
        HTTPInfoIndex hii ON ssi.index_id = hii.index_id
    LEFT JOIN
        HTTPInfo hi ON hii.httpinfo_id = hi.httpinfo_id
    WHERE
        (ni.details->'whois' IS NOT NULL OR hi.details->'ssl_info' IS NOT NULL)
),
DistinctCorrelatedSites AS (
    SELECT
        source_id,
        COALESCE(source_uid, '') AS source_uid,
        url,
        created_at,
        whois_info,
        ssl_info,
        MIN(netinfo_id) AS order_netinfo_id,
        MIN(httpinfo_id) AS order_httpinfo_id
    FROM
        WhoisAndSSLInfo
    GROUP BY
        source_id,
        source_uid,
        url,
        created_at,
        whois_info,
        ssl_info
)
SELECT
    source_id,
    source_uid,
    url,
    created_at,
    whois_info,
    ssl_info
FROM
    DistinctCorrelatedSites
`

var sqlNetInfoBody = `
SELECT
    source_uid,
    created_at,
    last_updated_at,
    details
FROM (
    SELECT
        COALESCE(s.source_uid, '') AS source_uid,
        ni.created_at,
        ni.last_updated_at,
        ni.details,
        MIN(ni.netinfo_id) AS netinfo_id
    FROM
        NetInfo ni
    JOIN
        NetInfoIndex nii ON ni.netinfo_id = nii.netinfo_id
    JOIN
        SearchIndex si ON nii.index_id = si.index_id
    LEFT JOIN
        SourceSearchIndex ssi ON si.index_id = ssi.index_id
    LEFT JOIN
        Sources s ON ssi.source_id = s.source_id
    LEFT JOIN
        KeywordIndex ki ON si.index_id = ki.index_id
    LEFT JOIN
        Keywords k ON ki.keyword_id = k.keyword_id
    WHERE
`

var sqlHTTPInfoBody = `
SELECT
    source_uid,
    created_at,
    last_updated_at,
    details
FROM (
    SELECT
        COALESCE(s.source_uid, '') AS source_uid,
        hi.created_at,
        hi.last_updated_at,
        hi.details,
        MIN(hi.httpinfo_id) AS httpinfo_id
    FROM
        HTTPInfo hi
    JOIN
        HTTPInfoIndex hii ON hi.httpinfo_id = hii.httpinfo_id
    JOIN
        SearchIndex si ON hii.index_id = si.index_id
    LEFT JOIN
        SourceSearchIndex ssi ON si.index_id = ssi.index_id
    LEFT JOIN
        Sources s ON ssi.source_id = s.source_id
    LEFT JOIN
        KeywordIndex ki ON si.index_id = ki.index_id
    LEFT JOIN
        Keywords k ON ki.keyword_id = k.keyword_id
    WHERE
`
