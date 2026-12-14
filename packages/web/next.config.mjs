/** @type {import('next').NextConfig} */
const nextConfig = {
  output: 'export', // Outputs a Single-Page Application (SPA).
  distDir: './dist', // Changes the build output directory to `./dist/`.
  experimental: {
    reactCompiler: true,
  },
};

// In `next dev`, optionally proxy /replicache/* to the Go server so the app and
// API share one origin (used by Amp orb portals; see .amp/services.yaml).
if (process.env.REPLICACHE_PROXY_TARGET) {
  nextConfig.rewrites = async () => [
    {
      source: '/replicache/:path*',
      destination: `${process.env.REPLICACHE_PROXY_TARGET}/:path*`,
    },
  ];
}

export default nextConfig;
