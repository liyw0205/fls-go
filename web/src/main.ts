import { createApp } from 'vue'
import { createPinia } from 'pinia'
import App from './App.vue'
import { createPanelRouter } from './router'
import './style.css'

const pinia = createPinia()
createApp(App).use(pinia).use(createPanelRouter(pinia)).mount('#app')
