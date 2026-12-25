import { createApp } from 'vue'
import { createPinia } from 'pinia'
import App from './App.vue'
import { createPanelRouter } from './router'
import { installPageNotifications } from './page-notifications'
import { installButtonFeedback } from './button-feedback'
import './style.css'

const pinia = createPinia()
const router = createPanelRouter(pinia)
installPageNotifications(router, pinia)
installButtonFeedback()
createApp(App).use(pinia).use(router).mount('#app')
