# Prototipo con Ray

Implementación de drop-the-node sobre Ray Core. Ray actúa como middleware: se encarga de la comunicación entre procesos, de dónde se ejecuta cada actor y de detectar cuándo uno muere.

## Requisitos

- Linux.
- Python 3.12 o superior.
- `ffmpeg` y `ffprobe` con el codificador `libopus` (`sudo apt install ffmpeg`). La versión forma parte de la configuración: otra versión puede producir otros bytes para el mismo archivo.
- PortAudio, para que `dtn play` suene por los altavoces (`sudo apt install libportaudio2`). Sin él, `dtn play --headless` funciona igual, sin sonido.

## Instalación

Desde esta carpeta (`prototype/`):

```bash
python3 -m venv .venv
. .venv/bin/activate
python3 -m pip install --upgrade pip
python3 -m pip install -r requirements.txt
```

Comprobar la instalación:

```bash
python3 -c 'import ray; print(ray.__version__)'   # debe mostrar 2.58.0
```

## Pruebas

```bash
python3 -m pytest           # resumen
python3 -m pytest -v        # una línea por prueba
```

Las pruebas de contrato comunes a las dos versiones están en [`tests/contract/`](../tests/contract/README.md), en la raíz del repositorio. Se ejecutan contra el prototipo en marcha, con Python 3.12 y las dependencias de `requirements.txt`.

Las pruebas que usan almacenes de Ray arrancan su propio Ray. Si ya hay uno en marcha en la máquina (por ejemplo, el de `ray start --head` para usar `dtn` o para la batería de contrato), fallan todas al empezar: hay que pararlo antes con `ray stop`.

`tests/test_ray_runtime.py` comprueba los comportamientos de Ray de los que depende el diseño. Por ejemplo, que un actor conserva su estado entre llamadas, que llamar a un actor muerto lanza `ActorDiedError` y que un actor muerto no se reinicia por defecto. 

## Arrancar los almacenes

Los almacenes y el agente de reparación son actores de Ray con nombre que siguen vivos entre una orden y otra, así que primero hace falta un cluster de Ray en marcha en esta máquina:

```bash
ray start --head
python3 -m dtn.admin start           # arranca los almacenes y el agente (si ya están, no hace nada)
python3 -m dtn.admin status          # pregunta a cada almacén y muestra la última ronda de reparación
python3 -m dtn.admin repair          # ejecuta ahora una ronda de reparación
python3 -m dtn.admin crash store-2   # mata con SIGKILL el proceso de un almacén (o del agente: repair)
python3 -m dtn.admin freeze store-2  # lo congela (SIGSTOP): vivo pero sin responder
python3 -m dtn.admin resume store-2  # lo reanuda (SIGCONT)
python3 -m dtn.admin corrupt store-2 ID_DE_OBJETO  # daña en disco su copia de un objeto
python3 -m dtn.admin stop            # elimina los almacenes y el agente; los datos quedan en disco
ray stop
```

Si `ray start --head` se queda esperando con «Failed to connect to GCS at address …:6379», otro programa ocupa el puerto 6379; suele ser un Redis instalado, que usa ese mismo puerto por defecto (`ss -ltn | grep 6379` lo muestra). Basta con usar otro: `ray start --head --port=6380`. Las órdenes encuentran el Ray de la máquina sea cual sea su puerto.

Cada almacén guarda sus objetos en `DTN_DATA_DIR/<nombre>` (por defecto `./data`). La primera vez, `start` guarda S y N en `DTN_DATA_DIR/cluster.json`, y después se niega a arrancar con otros valores. Un cliente que se conecta con otro `DTN_NUM_STORES` u otro `DTN_REPLICAS` que los almacenes también se detiene con un error. Tras un `crash`, Ray lo vuelve a arrancar solo y el almacén reconstruye su índice desde disco; `status` lo muestra con una encarnación nueva.

El agente de reparación repone las réplicas perdidas y borra los objetos que ninguna pista usa. Hace una ronda cada `DTN_REPAIR_INTERVAL_SECONDS`, otra en cuanto un almacén deja de responder o vuelve con una encarnación nueva, y otra cuando un almacén lleva `DTN_STORE_LOST_SECONDS` sin responder: solo entonces lo da por perdido y repone lo que guardaba.

## Uso

```bash
python3 -m dtn upload cancion.flac --title "Canción" --artist "Ana" --license CC-BY-4.0
python3 -m dtn search mar
python3 -m dtn list
python3 -m dtn withdraw TRACK_ID --reason "sin licencia"
python3 -m dtn play TRACK_ID              # suena por los altavoces; Ctrl-C la detiene
python3 -m dtn play TRACK_ID --headless   # mismo reloj y mismos eventos, sin sonido
```

`play` muestra cada evento de la reproducción mientras ocurre (`started`, `segment_received`, `source_switch`, `stall_start`/`stall_end`, `paused`/`resumed`, `finished`, `failed`, `stopped`) y al final un resumen con los cortes, los cambios de fuente y los segmentos que entregó cada almacén. Para ver la tolerancia a fallos, lo más cómodo es el panel (abajo). Ojo: un `python3 -m dtn.admin crash store-2` mientras suena casi nunca se nota, porque Ray reinicia el almacén en 0,5 s (experimento E1).

Las órdenes se conectan a los almacenes arrancados con `python3 -m dtn.admin start` (ver «Arrancar los almacenes»); si no hay ninguno en marcha, lo dicen y terminan con el código 4. Todas admiten `--json`, y el código de salida indica cómo terminó la operación (ver `docs/contract.md` § 6). Cada orden deja su registro (configuración y operaciones con su `op_id`) en `logs/dtn.log`, o donde diga `DTN_LOG_FILE`; con `-v` también se ve en la terminal. La configuración se lee de las variables `DTN_*` (ver «Parámetros» en `docs/decisions.md`); `DTN_RAY_NAMESPACE` elige el espacio de nombres de Ray, `dtn` por defecto.

## Panel web

```bash
python3 -m dtn.panel              # y abre http://127.0.0.1:8410
python3 -m dtn.panel --headless   # sin sonido, por ejemplo en una máquina sin tarjeta de sonido
```

«Escuchar» busca, sube, reproduce, pausa, detiene y retira pistas; «Sistema» muestra los almacenes, provoca en ellos los fallos del modelo de fallos (`kill -9`, congelar y reanudar, dañar una copia) y lanza la reparación, y, con una pista sonando, qué almacén entrega cada segmento, los cambios de fuente, el búfer y los cortes. El audio suena desde el proceso del panel, no desde el navegador. Solo acepta conexiones de esta máquina. Cómo se usa cada vista y un recorrido para demostrar cada fallo: `docs/panel.md`. Necesita los almacenes en marcha, como las órdenes; el puerto se cambia con `DTN_PANEL_PORT`. Su registro (configuración, órdenes recibidas y fallos provocados) sale por la terminal y se añade a `logs/dtn.log`, el mismo archivo que el de las órdenes.

## Estructura

```text
prototype/
├── README.md
├── requirements.txt   versiones fijas de Ray, sounddevice y pytest
├── pytest.ini         configuración de las pruebas
├── dtn/               código del prototipo
│   ├── errors.py      clases de error (P5)
│   ├── ids.py         identificadores SHA-256 (P2)
│   ├── objects.py     manifiestos, lápidas, metadatos y búsqueda
│   ├── media.py       recodificación con ffmpeg
│   ├── cluster.py     interfaz con el almacenamiento replicado
│   ├── fake_cluster.py  almacenamiento en memoria para las pruebas
│   ├── client.py      upload, search, list, withdraw y apertura de play
│   ├── playback.py    motor de reproducción: ventana, decodificación, salida y eventos
│   ├── cli.py         la orden dtn (python3 -m dtn)
│   ├── panel.py       panel web local (python3 -m dtn.panel)
│   ├── panel_static/  la página del panel: index.html y panel.js
│   ├── config.py      configuración del almacenamiento y del cliente (P6)
│   ├── logs.py        registro de las órdenes y del panel (P7)
│   ├── store.py       un almacén: disco, integridad y antigüedad, sin Ray
│   ├── store_actor.py el almacén como actor de Ray
│   ├── placement.py   orden de colocación de cada objeto
│   ├── detector.py    detector de fallos adaptativo
│   ├── ray_cluster.py almacenamiento replicado sobre los actores
│   ├── repair.py      agente de reparación y limpieza
│   └── admin.py       arrancar, consultar y matar almacenes
├── experiments/       experimentos controlados (registros en docs/experiments/)
│   ├── source_failure.py      E1: caída de una fuente durante la reproducción
│   └── concurrent_clients.py  E2: varios clientes a la vez durante la caída de un almacén
└── tests/             pruebas
    └── conftest.py    arranca una instancia local de Ray para las pruebas
```

## Experimentos

Cada experimento tiene su registro en `docs/experiments/`, con la predicción escrita antes de ejecutarlo, y su script aquí. Hay que pararlo todo antes (`python3 -m dtn.admin stop`), porque cada script arranca su propio Ray local.

E1 (caída de una fuente durante la reproducción, un cliente) tarda unos 45 min a velocidad real:

```bash
python3 -m experiments.source_failure --out ../docs/experiments/E1-resultados          # ejecutar
python3 -m experiments.source_failure --summarize ../docs/experiments/E1-resultados    # tabla de resultados
```

E2 (1, 4 y 8 clientes a la vez, cada uno un proceso aparte, durante la caída de uno o dos almacenes) tarda unos 35 min y necesita unos 4 GB de memoria libre con 8 clientes; `--clients 1,4` evita el caso de 8:

```bash
python3 -m experiments.concurrent_clients --out ../docs/experiments/E2-resultados          # ejecutar
python3 -m experiments.concurrent_clients --summarize ../docs/experiments/E2-resultados    # tablas de resultados
```

## Dónde deja Ray sus logs

Ray guarda los logs de cada ejecución fuera del repositorio, en `/tmp/ray/session_latest/logs/`.
