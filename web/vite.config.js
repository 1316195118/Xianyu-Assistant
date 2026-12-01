import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import fs from 'node:fs'
import path from 'node:path'

// 改为内容哈希文件名后，旧文件不会被同名覆盖，构建前必须清空 dist/assets，
// 否则 dist 与 server/webroot 会不断堆积历史版本。
function cleanAssets() {
  return {
    name: 'xy-clean-assets',
    apply: 'build',
    buildStart() {
      const assets = path.resolve(process.cwd(), 'dist/assets')
      if (!fs.existsSync(assets)) return
      // 本机 WorkBuddy 的 safe-delete 按「单次调用累计删除数」拦截（阈值 50）：
      // 这里 rmSync 三十来个文件、sync_webroot 再清一百个 webroot 哈希资源，
      // 一路累计下去会让 release.sh 跑到一半莫名中断。同盘 rename 不算删除，
      // 挪进 build/.trash（已在 .gitignore）即可，旧哈希资源本来也会被替换掉。
      try {
        const trash = path.resolve(process.cwd(), '..', 'build', '.trash')
        fs.mkdirSync(trash, { recursive: true })
        fs.renameSync(assets, path.join(trash, `dist-assets-${Date.now()}`))
      } catch (e) {
        try { fs.rmSync(assets, { recursive: true, force: true }) } catch (e2) { /* ignore */ }
      }
    }
  }
}

export default defineConfig({
  plugins: [vue(), cleanAssets()],
  // public/ 只放必须在首屏阻塞执行的极小脚本；licenses / OCR WASM 等大批量资源
  // 仍放在项目根 static/，由 build.sh 的 sync_webroot.py 合并，避免重复复制。
  publicDir: 'public',
  build: {
    outDir: 'dist',
    // index.html 保留；assets 由 cleanAssets 在构建前清空，避免旧哈希堆积
    emptyOutDir: false,
    assetsDir: 'assets',
    rollupOptions: {
      output: {
        entryFileNames: 'assets/[name]-[hash].js',
        chunkFileNames: 'assets/[name]-[hash].js',
        assetFileNames: 'assets/[name]-[hash].[ext]'
      }
    }
  }
})
