import { createApp } from 'vue'
import './style.css'
import App from './App.vue'
import { installDraggableModals } from './desktop/draggableModals'

installDraggableModals()
createApp(App).mount('#app')
