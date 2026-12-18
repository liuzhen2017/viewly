<script setup>
import { onMounted, onUnmounted, ref } from 'vue'
import { ElMessage } from 'element-plus'
import { api, uploadSmallFile } from '../api'
import { t } from '../i18n'

// AI 宣传片: photos + 一句话 → server-side ffmpeg template synthesis.
// Output lands in the clip library (ready for the publish matrix) and the
// job list below shows status + captions + the rendered video.

const brief = ref('')
const contact = ref('')
const title = ref('')
const template = ref('flyer')
const photos = ref([])
const uploading = ref(false)
const submitting = ref(false)
const jobs = ref([])
let timer = null

const busy = j => j.status === 'queued' || j.status === 'running'
const jobStatusType = { queued: 'info', running: 'warning', done: 'success', failed: 'danger' }

async function loadJobs() {
  try {
    jobs.value = await api.promos()
  } catch { /* keep old list on error */ }
}

async function onPicked(ev) {
  const files = [...ev.target.files].slice(0, 12 - photos.value.length)
  ev.target.value = ''
  if (!files.length) return
  uploading.value = true
  try {
    for (const f of files) {
      const r = await uploadSmallFile(f)
      photos.value.push({ url: r.cdn_url || r.url, name: f.name })
    }
  } catch (e) {
    ElMessage.error(e.message)
  } finally {
    uploading.value = false
  }
}

function rmPhoto(i) {
  photos.value.splice(i, 1)
}

async function gen() {
  if (!brief.value.trim() || !photos.value.length) {
    ElMessage.warning(t('promoEmpty'))
    return
  }
  submitting.value = true
  try {
    await api.createPromo({
      template: template.value,
      brief: brief.value,
      contact: contact.value,
      title: title.value,
      photos: photos.value.map(p => p.url),
    })
    ElMessage.success(t('promoStarted'))
    loadJobs()
  } catch (e) {
    ElMessage.error(e.message)
  } finally {
    submitting.value = false
  }
}

function parseScript(j) {
  try {
    return JSON.parse(j.script || '[]')
  } catch {
    return []
  }
}

onMounted(() => {
  loadJobs()
  timer = setInterval(() => {
    if (jobs.value.some(busy)) loadJobs()
  }, 3000)
})
onUnmounted(() => clearInterval(timer))
</script>

<template>
  <div>
    <h2>{{ t('promoTitle') }}</h2>

    <el-card>
      <el-form label-width="170px">
        <el-form-item :label="t('promoTpl')">
          <el-radio-group v-model="template">
            <el-radio value="flyer">{{ t('tplFlyer') }}</el-radio>
            <el-radio value="drone">{{ t('tplDrone') }}</el-radio>
          </el-radio-group>
        </el-form-item>
        <el-form-item :label="t('promoBrief')">
          <el-input v-model="brief" type="textarea" :rows="2" style="max-width: 560px"
                    :placeholder="t('promoBriefPh')" />
        </el-form-item>
        <el-form-item :label="t('promoName')">
          <el-input v-model="title" style="width: 360px" />
        </el-form-item>
        <el-form-item :label="t('promoContact')">
          <el-input v-model="contact" style="width: 360px" />
        </el-form-item>
        <el-form-item :label="t('promoPhotos')">
          <div>
            <label class="el-button el-button--primary el-button--small" style="position: relative; overflow: hidden">
              {{ t('upload') }}
              <input type="file" accept="image/*" multiple style="position: absolute; inset: 0; opacity: 0"
                     @change="onPicked" />
            </label>
            <div style="display: flex; gap: 10px; flex-wrap: wrap; margin-top: 10px">
              <div v-for="(p, i) in photos" :key="i"
                   style="position: relative; width: 90px; height: 90px; border-radius: 8px; overflow: hidden">
                <el-image :src="p.url" fit="cover" style="width: 90px; height: 90px" />
                <el-button size="small" circle style="position: absolute; top: 2px; right: 2px"
                           @click="rmPhoto(i)">×</el-button>
              </div>
            </div>
          </div>
        </el-form-item>
        <el-form-item>
          <el-button type="primary" :loading="submitting || uploading" @click="gen">{{ t('promoGo') }}</el-button>
          <el-button @click="loadJobs">{{ t('refresh') }}</el-button>
        </el-form-item>
      </el-form>
    </el-card>

    <h3 style="margin-top: 28px">{{ t('promoOut') }}</h3>
    <el-table :data="jobs" stripe>
      <el-table-column prop="id" label="ID" width="70" />
      <el-table-column prop="title" min-width="160" show-overflow-tooltip />
      <el-table-column :label="t('promoTpl')" width="110">
        <template #default="{ row }">
          <el-tag size="small">{{ row.template === 'drone' ? t('tplDrone') : t('tplFlyer') }}</el-tag>
        </template>
      </el-table-column>
      <el-table-column prop="brief" min-width="200" show-overflow-tooltip />
      <el-table-column :label="t('duration')" width="80">
        <template #default="{ row }">{{ row.duration_sec ? row.duration_sec + 's' : '—' }}</template>
      </el-table-column>
      <el-table-column :label="t('status')" width="110">
        <template #default="{ row }">
          <el-tag size="small" :type="jobStatusType[row.status]">
            {{ t({ queued: 'jobQueued', running: 'jobRunning', done: 'jobDone', failed: 'jobFailed' }[row.status] || row.status) }}
          </el-tag>
        </template>
      </el-table-column>
      <el-table-column prop="error" min-width="160" show-overflow-tooltip />
      <el-table-column :label="t('actions')" width="180">
        <template #default="{ row }">
          <template v-if="row.status === 'done' && row.output_clip_id">
            <el-button size="small" type="primary" @click="$router.push('/clips')">
              {{ t('promoOut') }} #{{ row.output_clip_id }}
            </el-button>
          </template>
          <span v-else-if="busy(row)" style="color: #999; font-size: 12px">…</span>
        </template>
      </el-table-column>
    </el-table>

    <el-card style="margin-top: 16px" v-if="jobs.length && jobs.find(j => j.status === 'done' && parseScript(j).length)">
      <template #header>{{ t('promoCaptions') }} — #{{ jobs[0].id }}</template>
      <div v-for="(line, i) in parseScript(jobs[0])" :key="i"
           style="padding: 4px 0; border-bottom: 1px dashed #eee">{{ line }}</div>
    </el-card>
  </div>
</template>