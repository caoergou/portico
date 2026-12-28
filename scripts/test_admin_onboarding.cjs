// Run with node --test after installing the web workspace's pinned dependencies.
// Keep these in one process so all pages share one Vite module graph.
require('./admin-settings.cjs')
require('./admin-accounts.cjs')
require('./admin-models.cjs')
require('./test_fixed_names_531.cjs')
require('./test_fixed_names_704.cjs')
