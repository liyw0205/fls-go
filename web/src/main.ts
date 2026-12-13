import { createApp } from 'vue'
import { createPinia } from 'pinia'
import App from './App.vue'
import { createPanelRouter } from './router'
import { installPageNotifications } from './page-notifications'
import './style.css'

const pinia = createPinia()
const router = createPanelRouter(pinia)
installPageNotifications(router, pinia)
createApp(App).use(pinia).use(router).mount('#app')
