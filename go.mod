module github.com/court-vision/moxie

go 1.26.10

require (
	github.com/court-vision/moxie/clients/go v0.0.0
	github.com/court-vision/typestry/go v0.0.0-20261227203326-72bc4db5d463
	github.com/danielgtaylor/huma/v2 v2.41.0
	github.com/google/uuid v1.6.0
	github.com/jackc/pgx/v5 v5.7.2
	github.com/rs/zerolog v1.35.1
)

require (
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.2 // indirect
	github.com/mattn/go-colorable v0.1.16 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	golang.org/x/crypto v0.59.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/text v0.44.0 // indirect
)

// Of the client it uses the package hardware, as it is here
replace github.com/court-vision/moxie/clients/go => ./clients/go
