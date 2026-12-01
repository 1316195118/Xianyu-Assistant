import { reactive } from 'vue'

// 独立进度窗口的唯一开关：点「立即更新」后打开，安装结束自动收起。
export const updateProgressState = reactive({ open: false, initial: null })

export function openUpdateProgress(info) {
  updateProgressState.initial = info
  updateProgressState.open = true
}

export function closeUpdateProgress() {
  updateProgressState.open = false
  updateProgressState.initial = null
}
