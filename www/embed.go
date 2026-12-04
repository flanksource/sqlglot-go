//go:build ui

package www

import "embed"

//go:generate pnpm install --frozen-lockfile
//go:generate pnpm build

//go:embed all:dist
var distFS embed.FS
