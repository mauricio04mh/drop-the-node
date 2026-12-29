# Arquitectura

Qué procesos forman el prototipo y cómo se comunican. Todo corre en una sola máquina, que es un único nodo de Ray. La versión nativa, sin Ray, está en [architecture-native.md](architecture-native.md).

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="architecture-dark.png">
  <img alt="Diagrama de procesos en una máquina: arriba los clientes (orden dtn, ffmpeg, panel web, navegador y administración), en medio los actores (agente de reparación y cinco almacenes) y abajo los procesos de Ray (gcs_server, raylet y auxiliares), con las conexiones entre ellos." src="architecture-light.png">
</picture>

## Cómo leer el diagrama

- **Cada tarjeta es un proceso del sistema operativo**, con el comando o el nombre con que aparece en el sistema y lo que hace. El código que ejecuta cada uno se detalla en «Procesos».
- **Cada flecha es una comunicación real entre procesos**, en el sentido de la petición. Los puntos marcan los procesos que abren las conexiones.
- **Etiquetas de origen:** *Nuestro código*, *Ray* (el middleware) o *Externo* (herramientas de terceros).
- **Etiquetas de papel:** un *driver de Ray* se conecta al clúster y hace llamadas; un *actor de Ray* es un proceso que Ray arranca, nombra y relanza.

Los procesos y las conexiones del diagrama se observaron con el sistema en marcha (`ps` y `ss`), no se dedujeron del código.

## Procesos

**Clientes**, procesos que lanza una persona. Los tres de nuestro código son *drivers* de Ray:

- **Orden `dtn`** (`python -m dtn`): un proceso por orden; sube, busca, lista, reproduce o retira y termina. Ejecuta las operaciones de pista (`client.py`), el motor de reproducción (`playback.py`) y su propio `RayCluster`, que decide a qué almacenes llamar.
- **ffmpeg:** proceso hijo del cliente, uno por subida y uno por reproducción. Recodifica el audio a Opus en segmentos fMP4 de 2 s al subir y los decodifica a muestras PCM al reproducir. Su versión forma parte de la configuración.
- **Panel web** (`python -m dtn.panel`): un servidor HTTP que solo atiende a la propia máquina. Tiene dentro lo mismo que la orden `dtn` (operaciones, reproducción y su propio `RayCluster`), así que el audio suena y se mide en este proceso.
- **Navegador:** muestra las vistas Escuchar y Sistema del panel y le envía las órdenes. Pide los eventos de la reproducción cada 250 ms. No habla con nada más.
- **Administración** (`python -m dtn.admin`): arranca, consulta y detiene los actores, lanza rondas de reparación y provoca los fallos del modelo de fallos: mata un almacén, lo congela y lo reanuda, o daña su copia de un objeto.

**Actores**, procesos que Ray arranca y relanza:

- **Almacenes** (`store-1` a `store-5`, cada uno un proceso `ray::StoreActor`): guardan un archivo por objeto en su propia carpeta, `DTN_DATA_DIR/store-N`, forzado al disco antes de confirmar, y comprueban el hash al guardar, al leer y en segundo plano. Atienden varias peticiones a la vez.
- **Agente de reparación** (`ray::RepairActor`): cada 30 s, y cuando un almacén cae o vuelve, pide a cada almacén su inventario con sus manifiestos y lápidas, repone las réplicas que faltan y borra lo que ninguna pista usa. Tiene su propio `RayCluster`, así que para los almacenes es un cliente más.

**Ray**, procesos del propio Ray, arrancados con `ray start --head`:

- **`gcs_server`** (puerto 6379, solo en el nodo principal): registro de los actores con nombre; crea, elimina y reconstruye actores. Por defecto guarda su estado en memoria.
- **`raylet`** (uno por nodo): arranca el proceso de cada actor, que queda como hijo suyo, y mantiene procesos de reserva preparados para los siguientes.
- **Auxiliares:** `dashboard`, `monitor`, `log_monitor` y dos agentes, para observación, registros y entornos de ejecución. El prototipo no los usa.

## Comunicación

| De | A | Qué |
|---|---|---|
| Navegador | Panel web | HTTP en `127.0.0.1:8410`: las órdenes y la consulta de eventos. No sale de la máquina. |
| Clientes y agente | Cada almacén | Una conexión directa por almacén. `RayCluster` decide a cuáles llama: escribe en 3, lee del primero que debería tener el objeto y pregunta a los 5 al buscar. El agente pide a cada uno su inventario en una sola petición (`survey`). |
| Clientes y agente | `gcs_server` | Buscan los almacenes por nombre. La administración, además, crea y elimina los actores. |
| `gcs_server` | `raylet` | Pide crear un actor o reconstruirlo cuando muere. |
| `raylet` | Cada actor | Arranca su proceso y lo vuelve a arrancar si cae. |
| Cliente | ffmpeg | Al subir, por archivos: ffmpeg lee el original del disco y deja los segmentos en una carpeta temporal, que el cliente lee al terminar. Al reproducir, por tuberías: el cliente le escribe los segmentos en orden y lee las muestras de audio a medida que salen. |
| Administración | Un almacén | Fuera de Ray: `kill -9` (caída) o `SIGSTOP` y `SIGCONT` (congelar y reanudar) a su proceso, o un byte cambiado en su copia de un objeto en el disco. |

## Qué es nuestro y qué pone Ray

Ray pone los procesos, sus nombres, sus reinicios y el transporte de cada llamada. Todo lo que decide qué pasa con los datos es código nuestro: está en `RayCluster` y en el motor de reproducción, que corren en cada cliente (y `RayCluster` también en el agente), y en los almacenes.

- **Colocación de las réplicas:** cada objeto vive en 3 de los 5 almacenes. Los almacenes se ordenan por *rendezvous hashing* sobre el identificador del objeto y se escribe en los 3 primeros que responden; cualquier cliente calcula el mismo orden sin preguntar a nadie.
- **Detección de fallos:** un plazo adaptativo por almacén; el que no responde a tiempo pasa a sospechoso y se readmite cuando vuelve a responder.
- **Cambio de fuente:** cada segmento se pide al primer almacén de su orden; si tarda, se pide también al siguiente, y si falla, se sigue con el siguiente.
- **Reproducción:** 16 s de búfer, decodificación con ffmpeg y un reloj propio que mide cada corte. Nunca se salta un segmento.
- **Reparación:** el agente compara inventarios y repone las réplicas que faltan.
- **Durabilidad e integridad:** cada almacén escribe en disco con `fsync` antes de confirmar y comprueba el SHA-256 al guardar, al leer y en segundo plano.

## Qué cae junto

- **Un almacén:** cae su proceso y nada más. Los clientes dejan de recibir respuesta de él y siguen con los demás; `raylet` lo vuelve a arrancar y el almacén reconstruye su índice desde el disco.
- **Un cliente** (la orden `dtn` o el panel): cae ese cliente y lo que estaba haciendo. Una subida a medias no deja nada visible, porque el manifiesto se escribe al final. Los almacenes y los demás clientes siguen.
- **El agente de reparación:** no se repone nada mientras está caído; Ray lo vuelve a arrancar.
- **`gcs_server`:** su estado solo está en memoria. Los clientes ya conectados siguen funcionando, porque hablan directamente con los almacenes, pero ninguno nuevo puede conectarse; a los 60 s se cierran todos los procesos de Ray, almacenes y clientes incluidos. Se comprobó matándolo mientras sonaba una pista.
- **La máquina:** caen todos los procesos a la vez, también los cinco almacenes. El prototipo tolera la caída de procesos, no la de la máquina.
