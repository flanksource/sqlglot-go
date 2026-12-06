IF OBJECT_ID(N'dbo.AsEnv', N'U') IS NULL
    CREATE TABLE dbo.AsEnv (
        EnvKey varchar(32) NOT NULL PRIMARY KEY,
        CountryName nvarchar(128) NULL,
        CountryCode varchar(10) NULL,
        CountryCodeOrdinal varchar(2) NULL,
        Environment nvarchar(128) NOT NULL,
        Sha varchar(64) NULL,
        LastDeployed datetime2(7) NOT NULL DEFAULT SYSUTCDATETIME()
    );
IF COL_LENGTH(N'dbo.AsEnv', N'CountryCodeOrdinal') IS NULL
    ALTER TABLE dbo.AsEnv ADD CountryCodeOrdinal varchar(2) NULL;
GO
DECLARE @country varchar(2) = NULLIF({{.country}}, N'');
DECLARE @environment nvarchar(128) = {{.environment}};
DECLARE @revision varchar(64) = {{.revision}};
DECLARE @token varchar(10), @name nvarchar(128);

SELECT @token = token, @name = country_name
FROM (VALUES
    ('BW', 'BOT', N'Botswana'),
    ('KE', 'KEN', N'Kenya'),
    ('MW', 'MAL', N'Malawi'),
    ('SZ', 'ESW', N'Eswatini'),
    ('UG', 'UGA', N'Uganda'),
    ('ZW', 'ZIM', N'Zimbabwe')
) AS countries (ordinal, token, country_name)
WHERE ordinal = @country;

IF @country IS NOT NULL AND @token IS NULL
    THROW 50000, 'Unrecognized deployment country', 1;

MERGE dbo.AsEnv WITH (HOLDLOCK) AS target
USING (SELECT 'current' AS EnvKey) AS source
ON target.EnvKey = source.EnvKey
WHEN MATCHED THEN UPDATE SET
    CountryName = COALESCE(@name, target.CountryName),
    CountryCode = COALESCE(@token, target.CountryCode),
    CountryCodeOrdinal = COALESCE(@country, target.CountryCodeOrdinal),
    Environment = @environment,
    Sha = @revision,
    LastDeployed = SYSUTCDATETIME()
WHEN NOT MATCHED THEN INSERT (EnvKey, CountryName, CountryCode, CountryCodeOrdinal, Environment, Sha, LastDeployed)
    VALUES ('current', @name, @token, @country, @environment, @revision, SYSUTCDATETIME());
